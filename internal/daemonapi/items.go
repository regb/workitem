package daemonapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
	"github.com/regb/workitem/internal/apiview"
	"github.com/regb/workitem/internal/app"
	view "github.com/regb/workitem/internal/app/view"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/itemnotes"
	itemlock "github.com/regb/workitem/internal/lock"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (s *Server) CreateItem(ctx context.Context, req *connect.Request[v1.CreateItemRequest]) (*connect.Response[v1.CreateItemResponse], error) {
	// A base commit that only the calling agent's clone slot has, such as
	// one it fetched itself, is copied into the store first. This runs
	// before the creation lock: it may take a while, and is idempotent.
	if _, err := s.App.CopyBaseFromCheckout(ctx, caller(ctx).principal.itemID, req.Msg.RepositoryId, req.Msg.Base); err != nil {
		return nil, rpcError(err)
	}
	unlock := s.lock(":create")
	defer unlock()
	r := proto.Clone(req.Msg).(*v1.CreateItemRequest)
	commandID := id()
	if r.RequestId != "" {
		sum := sha256.Sum256([]byte(caller(ctx).principal.String() + ":" + r.RequestId))
		commandID = "api-create:" + hex.EncodeToString(sum[:])
		if saved, found, err := s.Core.Database().CreatedItem(commandID); err != nil {
			return nil, err
		} else if found {
			value, err := s.item(ctx, saved.Manifest.ID)
			return response(&v1.CreateItemResponse{Item: value}, err)
		}
	}
	about := &model.ItemAbout{}
	record := &model.PromptRenderRecord{}
	var templateWarnings []string
	grantLevel, err := s.prepareTemplateItem(ctx, r, about, record, &templateWarnings)
	if err != nil {
		return nil, err
	}
	if !model.ValidID(r.RepositoryId) {
		return nil, invalid("valid repository_id is required")
	}
	if r.AgentProfile != "" {
		if _, found := s.App.Agents()[r.AgentProfile]; !found {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("agent profile %q not found", r.AgentProfile))
		}
	}
	if r.Title == "" && !r.GenerateTitle {
		return nil, invalid("title is required unless generate_title is set")
	}
	upstream, err := upstreamModel(r.Upstream)
	if err != nil {
		return nil, err
	}
	// An omitted upstream follows the creating item in the same repository.
	// An explicit empty upstream deliberately selects the integration branch.
	if r.Upstream == nil && caller(ctx).principal.itemID != "" {
		parent, err := s.App.Store.LoadManifest(caller(ctx).principal.itemID)
		if err != nil {
			return nil, rpcError(err)
		}
		if parent.Repository.ID == r.RepositoryId {
			upstream = &model.ItemUpstream{ItemID: parent.ID}
		}
	}
	base := r.Base
	source, err := s.Local.RepositorySource(ctx, r.RepositoryId, base)
	if err != nil {
		return nil, rpcError(err)
	}
	if source.Repository.Archived {
		return nil, precondition("repository is archived")
	}
	if !upstream.Empty() {
		candidate := model.Manifest{Repository: model.Repository{ID: r.RepositoryId, CurrentRoot: source.GitDir, IntegrationBranch: source.Repository.IntegrationBranch}, Upstream: upstream}
		if base == "" {
			base, err = s.App.ItemUpstreamBase(ctx, candidate)
		} else {
			_, err = s.App.ItemUpstreamBranch(ctx, candidate, false)
		}
		if err != nil {
			return nil, rpcError(err)
		}
	}
	var syncWarnings []string
	if base == "" && s.Config.Repo.FollowUpstream != "off" {
		view, err := s.Local.RepositoryViewSource(ctx, r.RepositoryId, "")
		if err != nil {
			return nil, rpcError(err)
		}
		if view.Repository.Upstream != nil {
			if _, err := s.Local.SyncRepository(ctx, coordinator.RepositorySyncRequest{Selector: r.RepositoryId, Mode: "ff"}); err != nil {
				syncWarnings = append(syncWarnings, "default base synchronization failed; using local integration branch: "+err.Error())
			}
			source, err = s.Local.RepositorySource(ctx, r.RepositoryId, "")
			if err != nil {
				return nil, rpcError(err)
			}
		}
	}
	if base != "" && base != r.Base {
		source, err = s.Local.RepositorySource(ctx, r.RepositoryId, base)
		if err != nil {
			return nil, rpcError(err)
		}
	}
	placement, err := s.resolvePlacementProfile(ctx, r.PlacementProfile, r.RepositoryId)
	if err != nil {
		return nil, err
	}
	repo := &model.Repository{ID: source.Repository.ID, Name: source.Repository.Name, IntegrationBranch: source.Repository.IntegrationBranch, RootAtCreation: source.GitDir, GitCommonDir: source.GitDir, CreatedFromCommit: source.Commit}
	prepared, err := s.App.PrepareNewWorkItem(ctx, app.NewWorkItemOptions{Repository: repo, Title: r.Title, Untitled: r.GenerateTitle && r.Title == "", Slug: r.Slug, Description: r.Description, Labels: r.Labels, NoDefaultLabels: true, DeepWork: r.DeepWork, Agent: r.AgentProfile, AgentSettings: r.AgentSettings})
	if err != nil {
		return nil, rpcError(err)
	}
	prepared.Manifest.Checkout.Specification.Executor = placement.Name
	prepared.Manifest.Checkout.Specification.FreshSlot = r.FreshSlot
	if r.Environment != "" && r.Environment != model.DefaultEnvironment {
		if err := s.requireEnvironmentChoice(ctx, source.Repository.ID, r.Environment); err != nil {
			return nil, err
		}
		prepared.Manifest.Environment, prepared.Manifest.EnvironmentChosenBy = r.Environment, caller(ctx).principal.String()
	}
	if !upstream.Empty() {
		prepared.Manifest.Upstream = upstream
	}
	if about.ItemID != "" {
		prepared.Manifest.About = about
	}
	if r.PromptTemplate != nil {
		prepared.Manifest.RenderRecord = record
	}
	origin := model.ActingOrigin(ctx)
	created, err := s.Local.CreateItem(ctx, coordinator.CreateItemRequest{Command: coordinator.CreateItemCommand{ID: commandID, ProtocolVersion: coordinator.ProtocolVersion, Manifest: prepared.Manifest, DescriptionDigest: coordinator.DescriptionDigest(r.Description), Actor: origin.Actor, For: origin.For, Cause: origin.Cause, CreatedAt: prepared.Manifest.CreatedAt}, Description: r.Description})
	if err != nil {
		if retained, found, _ := s.Core.Database().CreatedItem(commandID); found {
			return nil, partial(err, retained.Manifest.ID, "created item")
		}
		return nil, rpcError(err)
	}
	if grantLevel != model.AccessNone {
		_, err := s.GrantAccess(ctx, connect.NewRequest(&v1.GrantAccessRequest{
			Subject: "item:" + created.Manifest.ID,
			Target:  &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: r.AboutItemId},
			Level:   v1.AccessLevel(grantLevel),
		}))
		if err != nil {
			return nil, partial(err, created.Manifest.ID, "created item")
		}
	}
	if r.GenerateTitle {
		s.startJob(ctx, "suggest_title", created.Manifest.ID, r.RepositoryId, func(ctx context.Context, j *jobRun) error {
			// A model failure still yields the description's first line;
			// the job then records why the model did not title the item.
			title, generated := s.App.GenerateTitle(ctx, created.Manifest.ID, r.Description)
			if title == "" {
				return generated
			}
			unlock := s.lock(created.Manifest.ID)
			defer unlock()
			// The item lock does not hold off every writer: the agent's
			// start, for one, moves the revision under it. A stale revision
			// is retried while the title and description are still the ones
			// the title was made for.
			for attempt := 1; ; attempt++ {
				current, err := s.canonical(ctx, created.Manifest.ID, 0)
				if err != nil {
					return err
				}
				description, err := coordinator.ReadEditDescription(s.App.Store, created.Manifest.ID)
				if err != nil {
					return err
				}
				if current.Manifest.Title != prepared.Manifest.Title || description != r.Description {
					return nil
				}
				// The result is set before the title, so a client that sees
				// the title finds it; a failure clears it.
				if generated == nil {
					j.change(func(job *v1.Job) { job.Result = &v1.Job_Title{Title: &v1.TitleResult{Title: title}} })
				}
				if hook := s.beforeTitleSave.Load(); hook != nil {
					(*hook)(created.Manifest.ID)
				}
				_, err = s.UpdateItem(ctx, connect.NewRequest(&v1.UpdateItemRequest{ItemId: created.Manifest.ID, ExpectedRevision: uint32(current.Revision), Title: &title}))
				if connect.CodeOf(err) == connect.CodeAborted && attempt < maxTitleAttempts {
					continue
				}
				if err != nil {
					return err
				}
				return generated
			}
		})
	}
	value, err := s.item(ctx, created.Manifest.ID)
	return response(&v1.CreateItemResponse{Item: value, Warnings: append(append(prepared.Warnings, syncWarnings...), templateWarnings...)}, err)
}

// maxTitleAttempts bounds how often a generated title is saved again after
// the item changed under it.
const maxTitleAttempts = 5

func (s *Server) ResolveItem(ctx context.Context, req *connect.Request[v1.ResolveItemRequest]) (*connect.Response[v1.ResolveItemResponse], error) {
	if req.Msg.Path != "" && !filepath.IsAbs(req.Msg.Path) {
		return nil, invalid("path must be absolute")
	}
	m, err := s.App.ResolveItem(ctx, app.ResolveOptions{Selector: req.Msg.Selector, CWD: req.Msg.Path})
	return response(&v1.ResolveItemResponse{ItemId: m.ID}, err)
}
func (s *Server) observation(ctx context.Context, m model.Manifest) *v1.ItemObservation {
	return s.observationAt(ctx, m, 0)
}

// maxDelegationDepth bounds how deep an observation looks through
// delegations of delegations.
const maxDelegationDepth = 8

// agentConnection is a runtime's lost connection as the API names it.
func agentConnection(connection string) v1.AgentConnection {
	switch connection {
	case model.ConnectionReconnecting:
		return v1.AgentConnection_AGENT_CONNECTION_RECONNECTING
	case model.ConnectionUnreachable:
		return v1.AgentConnection_AGENT_CONNECTION_UNREACHABLE
	}
	return v1.AgentConnection_AGENT_CONNECTION_UNSPECIFIED
}

func (s *Server) observationAt(ctx context.Context, m model.Manifest, depth int) *v1.ItemObservation {
	out := &v1.ItemObservation{WorktreeStatus: v1.WorktreeStatus_WORKTREE_STATUS_ABSENT, Capturing: s.App.ReviewCaptures.Capturing(m.ID)}
	online := false
	var askedAt *time.Time
	if observed, err := s.Local.AgentObservation(ctx, m.ID); err == nil && observed.Found {
		v := observed.Observation
		online = v.ProcessOnline
		out.AgentStatus = agentStatus(v.Status)
		out.AgentReason = v.Reason
		out.ObservedAt = stamp(v.ObservedAt)
		out.BackgroundTasks = uint32(v.BackgroundTasks)
		for _, work := range v.Background {
			out.Background = append(out.Background, &v1.BackgroundTask{Id: work.ID, Label: work.Label, StartedAt: stamp(work.StartedAt)})
		}
		if v.Runtime != nil {
			out.Asking = v.Runtime.Readiness == "waiting_input"
			askedAt = v.Runtime.ReadinessObservedAt
			if reason := v.Runtime.Disconnected(); reason != "" && online {
				out.AgentConnection = agentConnection(v.Runtime.Connection)
				out.AgentReason = reason
			} else if !online && v.Runtime.State == model.AgentRuntimeStopped && v.Runtime.Problem != "" {
				out.AgentReason = v.Runtime.Problem
			}
		}
		if w := v.Worktree; w != nil {
			out.WorktreeStatus = worktreeStatus(w.Status)
			out.WorktreeReason = w.Reason
			out.WorktreeDirty = w.Dirty
			out.BranchMismatch = w.BranchMismatch
		}
	}
	if activity, err := s.Local.AttentionActivity(ctx, m.ID); err == nil {
		a := activity.Activity
		out.Activity = &v1.AttentionActivity{LastRequestedAt: optionalStamp(a.LastRequestedAt), LastCompletedAt: optionalStamp(a.LastCompletedAt), LastReadAt: optionalStamp(a.LastReadAt), LastUnreadAt: optionalStamp(a.LastUnreadAt), LastDeferredAt: optionalStamp(a.LastDeferredAt)}
		out.Unread = (view.Activity{LastRequestedAt: a.LastRequestedAt, LastCompletedAt: a.LastCompletedAt, LastReadAt: a.LastReadAt, LastUnreadAt: a.LastUnreadAt, LastDeferredAt: a.LastDeferredAt}).Unread()
	}
	if m.State == model.StateActive {
		if state, err := s.App.ReviewRecords.LoadReview(ctx, m.ID); err == nil {
			if standing, ok := state.Standing(); ok {
				out.Review = apiview.ReviewStanding(standing)
			}
		}
	}
	if m.State != model.StateClosed {
		if reason, starting := s.startingAgent(m.ID); starting {
			out.AgentStatus = v1.AgentStatus_AGENT_STATUS_BUSY
			out.AgentReason = reason
		} else if reason, failed := s.failedStart(m.ID); failed && !online && m.State == model.StateActive {
			out.AgentStatus = v1.AgentStatus_AGENT_STATUS_PROBLEM
			out.AgentReason = reason
		}
	}
	if m.State == model.StateActive && depth < maxDelegationDepth {
		out.WorkingDelegations = s.workingDelegations(ctx, m.ID, depth)
		if out.WorkingDelegations > 0 && out.AgentStatus == v1.AgentStatus_AGENT_STATUS_IDLE && out.BackgroundTasks == 0 {
			out.AgentReason = fmt.Sprintf("waiting on %d working delegation%s that will notify the agent", out.WorkingDelegations, plural(int(out.WorkingDelegations)))
		}
	}
	var merge *app.MergeRequest
	if m.State == model.StateActive && !m.Delegated() && !working(out) {
		if request, err := s.App.OutstandingMergeRequest(ctx, resolve(m.ID)); err == nil && request != nil {
			out.ReadyToMerge = !request.Outdated && !request.Conflicting
			if out.ReadyToMerge {
				merge = request
			}
		}
	}
	if m.State == model.StateActive {
		out.Actions = s.pendingActions(ctx, m, out, askedAt, merge)
	}
	out.NeedsAttention = m.State == model.StateActive && needsAttention(out, m.Waiting(time.Now()))
	if m.SnoozedUntil != nil && m.SnoozedUntil.After(time.Now()) && len(out.Actions) == 0 {
		out.NeedsAttention = false
	}
	if m.State == model.StateClosed {
		out.AgentStatus = 0
		out.NeedsAttention = false
	}
	return out
}

// agentStartingJobs are the jobs that start or replace an item's agent.
var agentStartingJobs = map[string]bool{"start_item": true, "start_agent": true, "restart_agent": true, "send_message": true, "acquire_control": true}

// startingAgent reports a job starting the item's agent, with its phase as
// the reason. Until the runtime exists, the coordinator cannot see it: the
// item would read idle, or a problem, while its checkout is set up.
func (s *Server) startingAgent(itemID string) (string, bool) {
	for _, job := range s.jobs.list(itemID, true) {
		if !agentStartingJobs[job.Kind] {
			continue
		}
		if job.Phase != "" && job.Phase != job.Kind {
			return "starting the agent: " + job.Phase, true
		}
		return "starting the agent", true
	}
	return "", false
}

// failedStart reports that the item's latest job to start its agent failed,
// with the job's error as the reason. Until the next start, the item has no
// agent to observe: the failure is what it shows instead.
func (s *Server) failedStart(itemID string) (string, bool) {
	for _, job := range s.jobs.list(itemID, false) {
		if !agentStartingJobs[job.Kind] {
			continue
		}
		if job.State != v1.JobState_JOB_STATE_FAILED {
			return "", false
		}
		if job.Error == "" {
			return "the agent failed to start", true
		}
		return "the agent failed to start: " + job.Error, true
	}
	return "", false
}

// needsAttention reports whether an active item needs the operator. A
// pending action always does, even on a waiting item: something concrete is
// asked of its owner. Otherwise a waiting item does not. An agent still
// working (busy, capturing code, or waiting on background work or on working
// delegations) needs no attention for being idle or for its checkout: a
// branch the agent switched or a checkout problem waits until it settles,
// when the item needs attention anyway. It does for an agent problem.
func needsAttention(o *v1.ItemObservation, waiting bool) bool {
	if len(o.Actions) > 0 {
		return true
	}
	if waiting {
		return false
	}
	if o.AgentStatus == v1.AgentStatus_AGENT_STATUS_PROBLEM {
		return true
	}
	return !working(o) && (o.AgentStatus == v1.AgentStatus_AGENT_STATUS_IDLE || o.WorktreeStatus == v1.WorktreeStatus_WORKTREE_STATUS_PROBLEM || o.BranchMismatch)
}

// pendingActions lists what an active item asks of its owner, oldest
// first: an unread reply and a merge request once its agent stopped
// working, a question, and, on an item a person owns, the access its agent
// was refused. A delegation's merge requests and refusals go to its owner's
// agent as notices instead.
func (s *Server) pendingActions(ctx context.Context, m model.Manifest, o *v1.ItemObservation, askedAt *time.Time, merge *app.MergeRequest) []*v1.PendingAction {
	out := observedActions(o, askedAt, merge)
	if !m.Delegated() {
		if requests, err := s.pendingAccessRequests(ctx, model.ItemPrincipal(m.ID)); err == nil {
			for _, request := range requests {
				target := request.ItemId
				if item, err := s.Local.CanonicalManifest(ctx, request.ItemId); err == nil {
					target = fmt.Sprintf("%q (%s)", item.Manifest.Title, request.ItemId)
				}
				out = append(out, &v1.PendingAction{Kind: v1.PendingActionKind_PENDING_ACTION_KIND_ACCESS, Since: request.LastRefusedAt, Summary: fmt.Sprintf("%s access to item %s", model.AccessLevel(request.Needed), target), Ref: request.ItemId, AccessLevel: request.Needed})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Since, out[j].Since
		return a != nil && (b == nil || a.AsTime().Before(b.AsTime()))
	})
	return out
}

// observedActions are the actions an item's observation shows: an unread
// reply once its agent stopped working, a merge request ready to merge,
// and a question.
func observedActions(o *v1.ItemObservation, askedAt *time.Time, merge *app.MergeRequest) []*v1.PendingAction {
	var out []*v1.PendingAction
	if o.Unread && !working(o) {
		var since *time.Time
		if a := o.Activity; a != nil {
			for _, at := range []*timestamppb.Timestamp{a.LastCompletedAt, a.LastUnreadAt} {
				if at != nil && (since == nil || at.AsTime().After(*since)) {
					t := at.AsTime()
					since = &t
				}
			}
		}
		out = append(out, &v1.PendingAction{Kind: v1.PendingActionKind_PENDING_ACTION_KIND_REPLY, Since: optionalStamp(since), Summary: "unread reply"})
	}
	if merge != nil {
		target := merge.Target.Branch
		if merge.Target.ItemID != "" {
			target = "item " + merge.Target.ItemID
		}
		if target == "" {
			target = "its upstream"
		}
		summary := fmt.Sprintf("merge %s into %s", merge.Revision, target)
		if merge.Rebase {
			summary += ", keeping its commits"
		}
		out = append(out, &v1.PendingAction{Kind: v1.PendingActionKind_PENDING_ACTION_KIND_MERGE, Since: stamp(merge.CreatedAt), Summary: summary, Ref: merge.Revision})
	}
	if o.Asking {
		summary := firstLine(o.AgentReason)
		if summary == "" {
			summary = "question to answer"
		}
		out = append(out, &v1.PendingAction{Kind: v1.PendingActionKind_PENDING_ACTION_KIND_QUESTION, Since: optionalStamp(askedAt), Summary: summary})
	}
	return out
}

// firstLine is the first nonempty line of text, trimmed.
func firstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}
func (s *Server) GetItem(ctx context.Context, req *connect.Request[v1.GetItemRequest]) (*connect.Response[v1.GetItemResponse], error) {
	c, err := s.canonical(ctx, req.Msg.ItemId, 0)
	if err != nil {
		return nil, rpcError(err)
	}
	shownItem, err := s.item(ctx, c.Manifest.ID)
	if err != nil {
		return nil, rpcError(err)
	}
	out := &v1.GetItemResponse{Item: shownItem, Observation: s.observation(ctx, c.Manifest)}
	if shown, showErr := s.App.ShowWorkItem(ctx, resolve(c.Manifest.ID)); showErr == nil && shown.Repository != nil {
		out.ComparisonRef = shown.Repository.Base
		if shown.Repository.Ahead != nil {
			n := uint32(*shown.Repository.Ahead)
			out.Ahead = &n
		}
		if shown.Repository.Behind != nil {
			n := uint32(*shown.Repository.Behind)
			out.Behind = &n
		}
	}
	if req.Msg.IncludeDescription {
		out.Description, err = coordinator.ReadEditDescription(s.App.Store, c.Manifest.ID)
	}
	out.Usage = s.shownTokenUsage(ctx, c.Manifest.ID)
	return response(out, err)
}
func (s *Server) summary(ctx context.Context, m model.Manifest) *v1.ItemSummary {
	return &v1.ItemSummary{Id: m.ID, Slug: m.Slug, Title: m.Title, State: state(m.State), Resolution: resolution(m.Resolution), Labels: m.Labels, DeepWork: m.DeepWork, RepositoryId: m.Repository.ID, RepositoryName: m.Repository.Name, Blockers: blockers(m.Blockers), Observation: s.observation(ctx, m), Priority: m.Priority, Pinned: m.Pinned, SnoozedUntil: optionalStamp(m.SnoozedUntil), UpdatedAt: stamp(m.UpdatedAt), CreatedAt: stamp(m.CreatedAt), Owner: m.OwnerPrincipal()}
}
func allowedState(states []v1.ItemState, m model.Manifest, defaults bool) bool {
	if len(states) == 0 {
		return !defaults || m.State != model.StateClosed
	}
	for _, state := range states {
		if stateName(state) == m.State {
			return true
		}
	}
	return false
}
func labelMatch(rules []*v1.LabelRule, labels []string) bool {
	for _, rule := range rules {
		switch v := rule.Rule.(type) {
		case *v1.LabelRule_Require:
			if !model.HasLabel(labels, v.Require) {
				return false
			}
		case *v1.LabelRule_Exclude:
			if model.HasLabel(labels, v.Exclude) {
				return false
			}
		case *v1.LabelRule_Unlabeled:
			if v.Unlabeled && len(labels) > 0 {
				return false
			}
		}
	}
	return true
}
func (s *Server) ListItems(ctx context.Context, req *connect.Request[v1.ListItemsRequest]) (*connect.Response[v1.ListItemsResponse], error) {
	r := req.Msg
	if r.IncludeDelegations && r.Owner != "" {
		return nil, invalid("include_delegations conflicts with owner")
	}
	for _, v := range r.States {
		if v < 1 || v > 3 {
			return nil, invalid("unknown item state")
		}
	}
	// Ordinary lists rank existing projections only. Fresh inspection is
	// explicit; a failed refresh leaves the list on the last observations.
	var warnings []string
	if r.Inspect {
		if _, err := s.Local.ActivityBarrier(ctx); err != nil {
			if ctx.Err() != nil {
				return nil, rpcError(err)
			}
			warnings = append(warnings, "live inspection did not finish in time; showing the last observations: "+err.Error())
		}
	}
	manifests, err := s.Local.ListManifests(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	ctx = context.WithValue(ctx, manifestsKey{}, manifests)
	ranks := map[string]int{}
	if r.Order == v1.ListOrder_LIST_ORDER_ATTENTION {
		q, err := s.Local.ActionabilitySnapshot(ctx, coordinator.ActionabilitySnapshotRequest{ProjectedOnly: true, Queue: coordinator.ActionabilityQueueOptions{Strategy: s.Config.Attention.Priority}})
		switch {
		case err == nil:
			for i, c := range q.Queue.Candidates {
				ranks[c.Manifest.ID] = i + 1
			}
		case ctx.Err() != nil:
			return nil, rpcError(err)
		default:
			warnings = append(warnings, "attention ranking did not finish in time; the list is not ranked: "+err.Error())
		}
	}
	visible, err := s.visibleTo(ctx)
	if err != nil {
		return nil, err
	}
	out := &v1.ListItemsResponse{Items: []*v1.ItemSummary{}, Warnings: warnings}
	for _, m := range manifests {
		if err := ctx.Err(); err != nil {
			return nil, rpcError(err)
		}
		if !visible(m) {
			continue
		}
		if m.State == model.StateActive && m.DeepWork && !m.Delegated() {
			out.DeepWorkActive++
		}
		if !allowedState(r.States, m, true) || !labelMatch(r.LabelRules, m.Labels) {
			continue
		}
		if r.AboutItemId != "" && (m.About == nil || m.About.ItemID != r.AboutItemId) {
			continue
		}
		if r.Owner != "" && m.OwnerPrincipal() != r.Owner {
			continue
		}
		if len(r.RepositoryIds) > 0 {
			found := false
			for _, repo := range r.RepositoryIds {
				if repo == m.Repository.ID {
					found = true
				}
			}
			if !found {
				continue
			}
		}
		// Items an item owns are its agent's to follow up: their attention
		// goes to it, as notices.
		if r.Owner == "" && r.AboutItemId == "" && !r.IncludeDelegations && m.Delegated() {
			continue
		}
		row := s.summary(ctx, m)
		if r.Order == v1.ListOrder_LIST_ORDER_ATTENTION {
			switch {
			case m.State == model.StateClosed:
				row.AttentionGroup = v1.AttentionGroup_ATTENTION_GROUP_CLOSED
			case m.State == model.StateBacklog:
				row.AttentionGroup = v1.AttentionGroup_ATTENTION_GROUP_BACKLOG
			case row.Observation.NeedsAttention:
				row.AttentionGroup = v1.AttentionGroup_ATTENTION_GROUP_NEEDS_ATTENTION
			case m.Waiting(time.Now()) || m.SnoozedUntil != nil && m.SnoozedUntil.After(time.Now()):
				row.AttentionGroup = v1.AttentionGroup_ATTENTION_GROUP_WAITING
			default:
				row.AttentionGroup = v1.AttentionGroup_ATTENTION_GROUP_WORKING
			}
			row.Section = listSection(row)
		}
		out.Items = append(out.Items, row)
	}
	out.Items = recentClosed(out.Items, r.ClosedLimit)
	sort.SliceStable(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		if r.Order == v1.ListOrder_LIST_ORDER_ATTENTION {
			if a.AttentionGroup != b.AttentionGroup {
				return a.AttentionGroup < b.AttentionGroup
			}
			if a.Pinned != b.Pinned {
				return a.Pinned
			}
			if a.Priority != b.Priority {
				return a.Priority > b.Priority
			}
			ra, rb := ranks[a.Id], ranks[b.Id]
			if ra != 0 && rb != 0 && ra != rb {
				return ra < rb
			}
			// Delegations have no attention rank. Keep them from splitting
			// ranked rows with the same attention group, pin and priority.
			if r.IncludeDelegations && (ra == 0) != (rb == 0) {
				return ra != 0
			}
		}
		if r.Order == v1.ListOrder_LIST_ORDER_CREATED || r.Order == v1.ListOrder_LIST_ORDER_CREATED_DESC {
			aCreated, bCreated := a.CreatedAt.AsTime(), b.CreatedAt.AsTime()
			if aCreated.Equal(bCreated) {
				return a.Id < b.Id
			}
			if r.Order == v1.ListOrder_LIST_ORDER_CREATED_DESC {
				return aCreated.After(bCreated)
			}
			return aCreated.Before(bCreated)
		}
		if !a.UpdatedAt.AsTime().Equal(b.UpdatedAt.AsTime()) {
			return a.UpdatedAt.AsTime().After(b.UpdatedAt.AsTime())
		}
		return a.Id < b.Id
	})
	start, end, next, err := page(r.PageToken, r.PageSize, len(out.Items), 0)
	if err != nil {
		return nil, err
	}
	out.Items, out.NextPageToken = out.Items[start:end], next
	return response(out, nil)
}

// recentClosed keeps the limit most recently updated closed rows, zero
// meaning 50, whatever order the list is then sorted in. Other rows stay.
func recentClosed(rows []*v1.ItemSummary, limit uint32) []*v1.ItemSummary {
	if limit == 0 {
		limit = 50
	}
	var closed []*v1.ItemSummary
	for _, row := range rows {
		if row.State == v1.ItemState_ITEM_STATE_CLOSED {
			closed = append(closed, row)
		}
	}
	if uint64(len(closed)) <= uint64(limit) {
		return rows
	}
	slices.SortStableFunc(closed, func(a, b *v1.ItemSummary) int {
		if c := b.UpdatedAt.AsTime().Compare(a.UpdatedAt.AsTime()); c != 0 {
			return c
		}
		return strings.Compare(a.Id, b.Id)
	})
	kept := map[string]bool{}
	for _, row := range closed[:limit] {
		kept[row.Id] = true
	}
	return slices.DeleteFunc(rows, func(row *v1.ItemSummary) bool {
		return row.State == v1.ItemState_ITEM_STATE_CLOSED && !kept[row.Id]
	})
}

func (s *Server) SearchItems(ctx context.Context, req *connect.Request[v1.SearchItemsRequest]) (*connect.Response[v1.SearchItemsResponse], error) {
	found := view.New(s.App.Store).Search(view.SearchOptions{Query: req.Msg.Query, Limit: 1 << 30}, s.Config.List.RepositoryFolders, func(m model.Manifest) view.SearchText {
		description, _ := coordinator.ReadEditDescription(s.App.Store, m.ID)
		notes, _ := itemnotes.Read(s.App.Store.ItemDir(m.ID))
		extra := view.SearchText{Description: description}
		for _, n := range notes {
			extra.Notes = append(extra.Notes, n.Text)
			if n.Attachment != nil {
				extra.Notes = append(extra.Notes, n.Attachment.Name)
			}
		}
		return extra
	})
	visible, err := s.visibleTo(ctx)
	if err != nil {
		return nil, err
	}
	out := &v1.SearchItemsResponse{Hits: []*v1.SearchHit{}}
	limit := req.Msg.Limit
	if limit == 0 {
		limit = 50
	}
	for _, hit := range found.Items {
		m, err := s.App.Store.LoadManifest(hit.ID)
		if err != nil {
			return nil, rpcError(err)
		}
		if !allowedState(req.Msg.States, m, false) || !visible(m) {
			continue
		}
		out.Total++
		if uint32(len(out.Hits)) < limit {
			out.Hits = append(out.Hits, &v1.SearchHit{Item: s.summary(ctx, m), Field: hit.Field, Excerpt: hit.Excerpt})
		}
	}
	return response(out, nil)
}
func (s *Server) command(ctx context.Context, itemID, kind string, expected uint32, patch func(*coordinator.ManifestCommand)) (coordinator.ManifestCommandResult, error) {
	c, err := s.canonical(ctx, itemID, expected)
	if err != nil {
		return coordinator.ManifestCommandResult{}, err
	}
	command := coordinator.ManifestCommand{ID: id(), ProtocolVersion: coordinator.ProtocolVersion, Type: kind, ItemID: itemID, ExpectedRevision: &c.Revision, MaxActive: s.Config.DeepWork.MaxActive, CreatedAt: time.Now().UTC()}
	origin := model.ActingOrigin(ctx)
	command.Actor, command.For, command.Cause = origin.Actor, origin.For, origin.Cause
	patch(&command)
	if expected != 0 {
		return s.Local.ExecuteManifestCommand(ctx, command)
	}
	return s.executeCurrentCommand(ctx, command)
}

// maxCurrentCommandAttempts bounds executeCurrentCommand's retries.
const maxCurrentCommandAttempts = 8

// executeCurrentCommand retries internal read-modify-write commands when an
// event or a blocker sweep advances the revision. The API item lock cannot
// exclude coordinator-owned writes. Explicit client fences must not use this.
// Only the commit is retried, never a delivery or other external side effect.
func (s *Server) executeCurrentCommand(ctx context.Context, command coordinator.ManifestCommand) (coordinator.ManifestCommandResult, error) {
	for attempt := 1; ; attempt++ {
		result, err := s.Local.ExecuteManifestCommand(ctx, command)
		// A revision that keeps moving under sustained contention is
		// reported after a few attempts rather than retried forever.
		if !errors.Is(err, apperr.Stale) || attempt >= maxCurrentCommandAttempts {
			return result, err
		}
		if err := ctx.Err(); err != nil {
			return coordinator.ManifestCommandResult{}, err
		}
		current, err := s.canonical(ctx, command.ItemID, 0)
		if err != nil {
			return coordinator.ManifestCommandResult{}, err
		}
		command.ExpectedRevision = &current.Revision
	}
}
func (s *Server) UpdateItem(ctx context.Context, req *connect.Request[v1.UpdateItemRequest]) (*connect.Response[v1.UpdateItemResponse], error) {
	r := req.Msg
	c, err := s.canonical(ctx, r.ItemId, r.ExpectedRevision)
	if err != nil {
		return nil, rpcError(err)
	}
	if r.SnoozedUntil != nil && r.ClearSnooze {
		return nil, invalid("snoozed_until and clear_snooze conflict")
	}
	if r.Owner != "" {
		if err := s.checkOwner(ctx, c.Manifest, r.Owner); err != nil {
			return nil, err
		}
		changed, err := s.command(ctx, r.ItemId, coordinator.CommandOwnerSet, r.ExpectedRevision, func(cmd *coordinator.ManifestCommand) { cmd.Owner = r.Owner })
		if err != nil {
			return nil, rpcError(err)
		}
		// The item that owned it hears that it no longer does, after this
		// request: telling it may wait on its agent.
		if from, to := c.Manifest.OwnerPrincipal(), changed.Manifest.OwnerPrincipal(); from != to && s.startCallback() {
			noticeCtx := model.WithOrigin(s.ctx, model.ActingOrigin(ctx))
			go func() {
				defer s.callbacks.Done()
				s.noticeTakeover(noticeCtx, changed.Manifest, from, to)
			}()
		}
		if !metadataEdited(r) {
			return response(&v1.UpdateItemResponse{Item: item(changed.Manifest, changed.Revision)}, nil)
		}
		if c, err = s.canonical(ctx, r.ItemId, 0); err != nil {
			return nil, rpcError(err)
		}
	}
	upstream, err := upstreamModel(r.Upstream)
	if err != nil {
		return nil, err
	}
	if upstream != nil && !upstream.Empty() {
		candidate := c.Manifest
		candidate.Upstream = upstream
		if _, err := s.App.ItemUpstreamBranch(ctx, candidate, false); err != nil {
			return nil, rpcError(err)
		}
	}
	var environment *string
	if r.Environment != nil {
		name := environmentName(*r.Environment)
		if name != c.Manifest.Environment {
			if err := s.checkEnvironmentChange(ctx, c.Manifest, name); err != nil {
				return nil, err
			}
			environment = &name
		}
	}
	edit := &coordinator.MetadataEdit{Environment: environment, EnvironmentChosenBy: caller(ctx).principal.String(), Upstream: upstream, Title: r.Title, AddLabels: r.AddLabels, RemoveLabels: r.RemoveLabels, DeepWork: r.DeepWork, Priority: r.Priority, Pinned: r.Pinned, ClearSnooze: r.ClearSnooze}
	if r.SnoozedUntil != nil {
		if err := r.SnoozedUntil.CheckValid(); err != nil {
			return nil, invalid(err.Error())
		}
		t := r.SnoozedUntil.AsTime()
		edit.SnoozedUntil = &t
	}
	if r.Description != nil {
		old, err := coordinator.ReadEditDescription(s.App.Store, r.ItemId)
		if err != nil {
			return nil, rpcError(err)
		}
		edit.PreviousDescriptionDigest = coordinator.DescriptionDigest(old)
		edit.DescriptionDigest = coordinator.DescriptionDigest(*r.Description)
	}
	result, err := s.Local.EditItem(ctx, coordinator.EditItemRequest{Command: coordinator.ManifestCommand{ID: id(), ProtocolVersion: coordinator.ProtocolVersion, Type: coordinator.CommandEdit, ItemID: r.ItemId, ExpectedRevision: &c.Revision, Actor: model.ActorFrom(ctx), For: model.ActingOrigin(ctx).For, Edit: edit, CreatedAt: time.Now().UTC()}, Description: r.Description})
	if err != nil {
		if after, readErr := s.canonical(ctx, r.ItemId, 0); readErr == nil && !reflect.DeepEqual(after.Manifest, c.Manifest) {
			return nil, partial(err, r.ItemId, "updated item")
		}
	}
	return response(&v1.UpdateItemResponse{Item: item(result.Manifest, result.Revision)}, err)
}
func (s *Server) SetItemState(ctx context.Context, req *connect.Request[v1.SetItemStateRequest]) (*connect.Response[v1.SetItemStateResponse], error) {
	r := req.Msg
	c, err := s.canonical(ctx, r.ItemId, r.ExpectedRevision)
	if err != nil {
		return nil, rpcError(err)
	}
	if r.State < 1 || r.State > 3 {
		return nil, invalid("valid state is required")
	}
	if c.Manifest.State == stateName(r.State) {
		return response(&v1.SetItemStateResponse{Item: item(c.Manifest, c.Revision)}, nil)
	}
	if c.Manifest.State == model.StateClosed && r.State == v1.ItemState_ITEM_STATE_ACTIVE {
		return nil, precondition("reopen to backlog before activating")
	}
	// Closing and reopening need what CloseItem and ReopenItem do.
	if r.State == v1.ItemState_ITEM_STATE_CLOSED || c.Manifest.State == model.StateClosed {
		if err := s.requireLevel(ctx, req.Spec().Procedure, r.ItemId, model.AccessManage); err != nil {
			return nil, err
		}
	}
	if r.State != v1.ItemState_ITEM_STATE_ACTIVE {
		if c.Manifest.Checkout.Claim != nil {
			return nil, precondition("item still holds a workspace claim")
		}
		running, err := s.App.AgentRuntimeStatus(ctx, resolve(r.ItemId))
		if err != nil {
			return nil, err
		}
		if running.Online {
			return nil, precondition("agent is still running")
		}
	}
	if r.State == v1.ItemState_ITEM_STATE_CLOSED && (r.Resolution < 1 || r.Resolution > 3) {
		return nil, invalid("closing requires a resolution")
	}
	result, err := s.command(ctx, r.ItemId, coordinator.CommandStateSet, r.ExpectedRevision, func(c *coordinator.ManifestCommand) {
		// Capacity is the operator's to override, not an agent's.
		c.Force = r.OverrideCapacity && !caller(ctx).principal.item()
		c.TargetState = stateName(r.State)
		c.Resolution = resolutionName(r.Resolution)
	})
	if err != nil {
		if after, readErr := s.canonical(ctx, r.ItemId, 0); readErr == nil && after.Manifest.State == stateName(r.State) {
			return nil, partial(err, r.ItemId, "changed item state")
		}
	}
	if err == nil && r.State == v1.ItemState_ITEM_STATE_CLOSED {
		s.returnDelegations(r.ItemId)
	}
	return response(&v1.SetItemStateResponse{Item: item(result.Manifest, result.Revision)}, err)
}
func (s *Server) DeleteItem(ctx context.Context, req *connect.Request[v1.DeleteItemRequest]) (*connect.Response[v1.DeleteItemResponse], error) {
	if !req.Msg.Confirm {
		return nil, precondition("deletion requires confirm")
	}
	c, err := s.canonical(ctx, req.Msg.ItemId, 0)
	if err != nil {
		return nil, rpcError(err)
	}
	guard, err := itemlock.AcquireOperation(ctx, s.App.Store.LockPath(c.Manifest.ID))
	if err != nil {
		return nil, rpcError(err)
	}
	defer guard.Release()
	// Re-read under the same operation lock used by review publication.
	c, err = s.canonical(ctx, req.Msg.ItemId, 0)
	if err != nil {
		return nil, rpcError(err)
	}
	if c.Manifest.State != model.StateClosed || c.Manifest.Checkout.Claim != nil {
		return nil, precondition("delete requires a closed, released item")
	}
	running, err := s.App.AgentRuntimeStatus(ctx, resolve(req.Msg.ItemId))
	if err != nil {
		return nil, err
	}
	if running.Online {
		return nil, precondition("agent is still running")
	}
	err = s.App.Store.RemoveItem(req.Msg.ItemId)
	if err != nil {
		if _, readErr := s.canonical(ctx, req.Msg.ItemId, 0); readErr != nil {
			return nil, partial(err, req.Msg.ItemId, "deleted item record")
		}
	}
	if err == nil {
		if cleanupErr := s.App.DeleteReviewSnapshots(ctx, c.Manifest); cleanupErr != nil {
			return nil, partial(cleanupErr, req.Msg.ItemId, "deleted item record")
		}
	}
	return response(&v1.DeleteItemResponse{}, err)
}
func (s *Server) MarkRead(ctx context.Context, req *connect.Request[v1.MarkReadRequest]) (*connect.Response[v1.MarkReadResponse], error) {
	c, err := s.canonical(ctx, req.Msg.ItemId, 0)
	if err != nil {
		return nil, rpcError(err)
	}
	observation := s.observation(ctx, c.Manifest)
	if req.Msg.Unread {
		if observation.Unread {
			return response(&v1.MarkReadResponse{}, nil)
		}
		_, err := s.App.MarkUnread(ctx, resolve(req.Msg.ItemId))
		return response(&v1.MarkReadResponse{}, err)
	}
	if req.Msg.HistoryLeafId != "" {
		history, err := s.GetHistory(ctx, connect.NewRequest(&v1.GetHistoryRequest{ItemId: req.Msg.ItemId, LeafId: req.Msg.HistoryLeafId}))
		if err != nil {
			return nil, err
		}
		var at time.Time
		for _, message := range history.Msg.Messages {
			if message.Time != nil && message.Time.AsTime().After(at) {
				at = message.Time.AsTime()
			}
		}
		if at.IsZero() {
			return response(&v1.MarkReadResponse{}, nil)
		}
		if observation.Activity != nil && observation.Activity.LastReadAt != nil && !at.After(observation.Activity.LastReadAt.AsTime()) {
			return response(&v1.MarkReadResponse{}, nil)
		}
		err = s.App.Store.AppendEvent(ctx, req.Msg.ItemId, model.NewEventFrom(ctx, at, "attention.read", map[string]any{"at": at, "history_leaf_id": req.Msg.HistoryLeafId}))
		return response(&v1.MarkReadResponse{}, err)
	}
	if !observation.Unread && observation.Activity != nil && observation.Activity.LastReadAt != nil {
		return response(&v1.MarkReadResponse{}, nil)
	}
	_, err = s.App.MarkRead(ctx, resolve(req.Msg.ItemId))
	return response(&v1.MarkReadResponse{}, err)
}
func (s *Server) DeferItem(ctx context.Context, req *connect.Request[v1.DeferItemRequest]) (*connect.Response[v1.DeferItemResponse], error) {
	if _, err := s.canonical(ctx, req.Msg.ItemId, 0); err != nil {
		return nil, rpcError(err)
	}
	value, err := s.Local.AttentionActivity(ctx, req.Msg.ItemId)
	if err != nil {
		return nil, rpcError(err)
	}
	a := value.Activity
	if a.LastDeferredAt != nil {
		newActivity := false
		for _, at := range []*time.Time{a.LastRequestedAt, a.LastCompletedAt, a.LastUnreadAt} {
			if at != nil && at.After(*a.LastDeferredAt) {
				newActivity = true
			}
		}
		if !newActivity {
			return response(&v1.DeferItemResponse{}, nil)
		}
	}
	_, err = s.App.RecordAttentionDefer(ctx, resolve(req.Msg.ItemId))
	return response(&v1.DeferItemResponse{}, err)
}
func (s *Server) ListItemEvents(ctx context.Context, req *connect.Request[v1.ListItemEventsRequest]) (*connect.Response[v1.ListItemEventsResponse], error) {
	if _, err := s.canonical(ctx, req.Msg.ItemId, 0); err != nil {
		return nil, rpcError(err)
	}
	events, err := s.Core.Database().ListItemEvents(req.Msg.ItemId)
	if err != nil {
		return nil, rpcError(err)
	}
	start, end, next, err := page(req.Msg.PageToken, req.Msg.PageSize, len(events), 0)
	if err != nil {
		return nil, err
	}
	out := &v1.ListItemEventsResponse{NextPageToken: next}
	for _, e := range events[start:end] {
		out.Events = append(out.Events, &v1.ItemEvent{Id: e.ID, Type: e.Type, Actor: e.Actor, ForUser: e.For, Cause: e.Cause, Time: stamp(e.Timestamp), PayloadJson: string(e.Payload)})
	}
	return response(out, nil)
}
func (s *Server) AddBlocker(ctx context.Context, req *connect.Request[v1.AddBlockerRequest]) (*connect.Response[v1.AddBlockerResponse], error) {
	r := req.Msg
	if r.Kind < v1.BlockerKind_BLOCKER_KIND_TIME || r.Kind > v1.BlockerKind_BLOCKER_KIND_USAGE {
		return nil, invalid("valid blocker kind is required")
	}
	if r.Until != nil {
		if err := r.Until.CheckValid(); err != nil {
			return nil, invalid(err.Error())
		}
	}
	b := model.Blocker{Kind: strings.ToLower(strings.TrimPrefix(r.Kind.String(), "BLOCKER_KIND_")), ItemID: r.BlockingItemId, Event: r.Event, Label: r.Label, Meta: r.Meta, Provider: r.Provider, FollowUp: r.FollowUp}
	if r.Until != nil {
		t := r.Until.AsTime()
		b.Until = &t
	}
	result, err := s.command(ctx, r.ItemId, coordinator.CommandBlockerAdd, 0, func(c *coordinator.ManifestCommand) { c.Blockers = []model.Blocker{b} })
	out := &v1.AddBlockerResponse{Item: item(result.Manifest, result.Revision)}
	if len(result.Manifest.Blockers) > 0 {
		out.Blocker = blockers(result.Manifest.Blockers)[len(result.Manifest.Blockers)-1]
	}
	return response(out, err)
}
func (s *Server) ClearBlocker(ctx context.Context, req *connect.Request[v1.ClearBlockerRequest]) (*connect.Response[v1.ClearBlockerResponse], error) {
	if req.Msg.BlockerId == "" && !req.Msg.ClearAll {
		return nil, invalid("blocker_id or clear_all is required")
	}
	result, err := s.command(ctx, req.Msg.ItemId, coordinator.CommandBlockerClear, 0, func(c *coordinator.ManifestCommand) {
		if !req.Msg.ClearAll {
			c.BlockerID = req.Msg.BlockerId
		}
		c.DropFollowUp = req.Msg.DropFollowUp
	})
	return response(&v1.ClearBlockerResponse{Item: item(result.Manifest, result.Revision)}, err)
}
func note(n itemnotes.Note) *v1.Note {
	out := &v1.Note{Time: stamp(n.Time), Text: n.Text, Head: n.Head}
	if n.Attachment != nil {
		a := n.Attachment
		out.Attachment = &v1.Attachment{Name: a.Name, Sha256: a.SHA256, Size: uint32(a.Size), ContentType: a.Type, Path: a.Path}
	}
	return out
}
func (s *Server) AddNote(ctx context.Context, req *connect.Request[v1.AddNoteRequest]) (*connect.Response[v1.AddNoteResponse], error) {
	n, err := s.Local.AddNote(ctx, coordinator.AddNoteRequest{ItemID: req.Msg.ItemId, Text: req.Msg.Text})
	return response(&v1.AddNoteResponse{Note: note(n)}, err)
}
func (s *Server) Attach(ctx context.Context, req *connect.Request[v1.AttachRequest]) (*connect.Response[v1.AttachResponse], error) {
	if req.Msg.CheckoutPath != "" {
		c, err := s.canonical(ctx, req.Msg.ItemId, 0)
		if err != nil {
			return nil, rpcError(err)
		}
		if c.Manifest.Checkout.Claim == nil {
			return nil, invalid("checkout_path requires a current workspace claim")
		}
	}
	n, err := s.Local.Attach(ctx, coordinator.AttachRequest{ItemID: req.Msg.ItemId, Name: req.Msg.Name, Content: req.Msg.Content, Text: req.Msg.Text, Path: req.Msg.CheckoutPath})
	return response(&v1.AttachResponse{Note: note(n)}, err)
}
func (s *Server) ListNotes(ctx context.Context, req *connect.Request[v1.ListNotesRequest]) (*connect.Response[v1.ListNotesResponse], error) {
	if _, err := s.canonical(ctx, req.Msg.ItemId, 0); err != nil {
		return nil, rpcError(err)
	}
	notes, err := itemnotes.Read(s.App.Store.ItemDir(req.Msg.ItemId))
	start, end, next, pageErr := page(req.Msg.PageToken, req.Msg.PageSize, len(notes), maxPage)
	if pageErr != nil {
		return nil, pageErr
	}
	out := &v1.ListNotesResponse{Notes: []*v1.Note{}, Attachments: []*v1.CurrentAttachment{}, NextPageToken: next}
	for _, n := range notes[start:end] {
		out.Notes = append(out.Notes, note(n))
	}
	for _, a := range itemnotes.Attachments(notes) {
		out.Attachments = append(out.Attachments, &v1.CurrentAttachment{Attachment: note(itemnotes.Note{Attachment: &a.Attachment}).Attachment, Time: stamp(a.Time)})
	}
	return response(out, err)
}
func (s *Server) ReadAttachment(ctx context.Context, req *connect.Request[v1.ReadAttachmentRequest], stream *connect.ServerStream[v1.ReadAttachmentResponse]) error {
	if err := s.authorize(ctx, corev1connect.ItemServiceReadAttachmentProcedure, requestItem(corev1connect.ItemServiceReadAttachmentProcedure, req.Msg)); err != nil {
		return err
	}
	if _, err := s.canonical(ctx, req.Msg.ItemId, 0); err != nil {
		return rpcError(err)
	}
	// Every note is searched, not a page of them.
	notes, err := itemnotes.Read(s.App.Store.ItemDir(req.Msg.ItemId))
	if err != nil {
		return rpcError(err)
	}
	var meta *v1.Attachment
	for _, n := range notes {
		if a := note(n).Attachment; a != nil && a.Sha256 == req.Msg.Sha256 {
			meta = a
		}
	}
	if meta == nil {
		return connect.NewError(connect.CodeNotFound, fmt.Errorf("attachment not found"))
	}
	file, err := itemnotes.OpenBlob(s.App.Store.ItemDir(req.Msg.ItemId), req.Msg.Sha256)
	if err != nil {
		return rpcError(err)
	}
	defer file.Close()
	buffer := make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := file.Read(buffer)
		if n > 0 || meta != nil {
			if send := stream.Send(&v1.ReadAttachmentResponse{Attachment: meta, Chunk: buffer[:n]}); send != nil {
				return send
			}
			meta = nil
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// listSection places a row in the built-in work list, for every client: the
// attention group, with active work whose agent or checkout has a problem
// apart under NEEDS FIXING. A waiting item stays WAITING. An item ready to
// merge needs attention like any other, in its rank; its observation's
// ready_to_merge says which action it waits for.
func listSection(row *v1.ItemSummary) v1.ListSection {
	switch row.AttentionGroup {
	case v1.AttentionGroup_ATTENTION_GROUP_CLOSED:
		return v1.ListSection_LIST_SECTION_CLOSED
	case v1.AttentionGroup_ATTENTION_GROUP_BACKLOG:
		return v1.ListSection_LIST_SECTION_BACKLOG
	case v1.AttentionGroup_ATTENTION_GROUP_WAITING:
		return v1.ListSection_LIST_SECTION_WAITING
	}
	if o := row.Observation; o != nil && (o.AgentStatus == v1.AgentStatus_AGENT_STATUS_PROBLEM || o.WorktreeStatus == v1.WorktreeStatus_WORKTREE_STATUS_PROBLEM) {
		return v1.ListSection_LIST_SECTION_NEEDS_FIXING
	}
	if row.AttentionGroup == v1.AttentionGroup_ATTENTION_GROUP_WORKING {
		return v1.ListSection_LIST_SECTION_IN_PROGRESS
	}
	return v1.ListSection_LIST_SECTION_NEEDS_ATTENTION
}

// metadataEdited reports an update that changes more than the owner.
func metadataEdited(r *v1.UpdateItemRequest) bool {
	return r.Environment != nil || r.Upstream != nil || r.Title != nil || r.Description != nil || len(r.AddLabels) > 0 || len(r.RemoveLabels) > 0 || r.DeepWork != nil || r.Priority != nil || r.Pinned != nil || r.SnoozedUntil != nil || r.ClearSnooze
}

// checkOwner allows giving an item another owner: only a person decides
// who an item is for, the owner must be a person or an open item, and no
// item may end up owning itself through its delegations.
func (s *Server) checkOwner(ctx context.Context, target model.Manifest, owner string) error {
	if caller(ctx).principal.item() {
		return connect.NewError(connect.CodePermissionDenied, errors.New("changing an item's owner is for a person, not an item's agent"))
	}
	if !model.ValidPrincipal(owner) {
		return invalid(fmt.Sprintf("invalid owner %q: use user:operator or item:<id>", owner))
	}
	ownerID := model.PrincipalItem(owner)
	if ownerID == "" {
		return nil
	}
	if ownerID == target.ID {
		return invalid("an item cannot own itself")
	}
	other, err := s.canonical(ctx, ownerID, 0)
	if err != nil {
		return rpcError(err)
	}
	if other.Manifest.State == model.StateClosed {
		return precondition(fmt.Sprintf("item %s is closed and cannot own items", ownerID))
	}
	for _, up := range model.OwnerChain(other.Manifest, s.manifestLookup(ctx)) {
		if up.ID == target.ID {
			return precondition(fmt.Sprintf("item %s is owned, through its owners, by %s: it cannot own it", ownerID, target.ID))
		}
	}
	return nil
}

// working reports whether an observed item is at work: its agent busy and
// not waiting on a question, or waiting on work that will re-activate it.
func working(o *v1.ItemObservation) bool {
	return o.AgentStatus == v1.AgentStatus_AGENT_STATUS_BUSY && !o.Asking || o.Capturing || o.BackgroundTasks > 0 || o.WorkingDelegations > 0
}

// workingDelegations counts the active items the item delegated that are
// working. A list shares one read of the manifests among its rows.
func (s *Server) workingDelegations(ctx context.Context, itemID string, depth int) uint32 {
	manifests, ok := ctx.Value(manifestsKey{}).([]model.Manifest)
	if !ok {
		var err error
		if manifests, err = s.Local.ListManifests(ctx); err != nil {
			return 0
		}
		ctx = context.WithValue(ctx, manifestsKey{}, manifests)
	}
	return countWorking(manifests, itemID, func(m model.Manifest) *v1.ItemObservation { return s.observationAt(ctx, m, depth+1) })
}

// countWorking counts the active items the item delegated that are working,
// as observe sees them.
func countWorking(manifests []model.Manifest, itemID string, observe func(model.Manifest) *v1.ItemObservation) uint32 {
	owner := model.ItemPrincipal(itemID)
	count := uint32(0)
	for _, m := range manifests {
		if m.State == model.StateActive && m.OwnerPrincipal() == owner && working(observe(m)) {
			count++
		}
	}
	return count
}

// manifestsKey carries a request's manifests to the observations it makes.
type manifestsKey struct{}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// requireEnvironmentChoice checks that a repository has the named
// environment and that the caller may give it to an item.
func (s *Server) requireEnvironmentChoice(ctx context.Context, repositoryID, name string) error {
	if !model.ValidEnvironmentName(name) {
		return invalid(fmt.Sprintf("%q is not an environment name", name))
	}
	if _, err := s.Local.NamedEnvironment(ctx, repositoryID, name); err != nil {
		return rpcError(err)
	}
	return s.requireTargetLevel(ctx, "give an item an environment", environmentTarget(repositoryID, name), model.AccessWrite)
}

// checkEnvironmentChange allows changing an item's environment only while
// its agent is stopped, and not while it holds an enclosing slot, whose
// files and processes may keep what the agent was given.
func (s *Server) checkEnvironmentChange(ctx context.Context, m model.Manifest, name string) error {
	if s.App.AgentProcessAlive(m.ID) {
		return precondition(fmt.Sprintf("item %s's agent is running: stop it before changing its environment", m.ID))
	}
	if claim := m.Checkout.Claim; claim != nil && claim.Placement != nil && model.IsolationRank(claim.Placement.Isolation) >= model.IsolationRank("container") {
		return precondition(fmt.Sprintf("item %s holds a %s slot, which may keep its current environment: shelve it first", m.ID, claim.Placement.Isolation))
	}
	if name == "" {
		return nil
	}
	return s.requireEnvironmentChoice(ctx, m.Repository.ID, name)
}
