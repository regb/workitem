package coordinator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/apperr"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/priority"
	"github.com/regb/workitem/internal/store"
	bolt "go.etcd.io/bbolt"
)

const (
	CommandLabelsAdd    = "item.labels.add"
	CommandLabelsRemove = "item.labels.remove"
	CommandDeepWorkSet  = "item.deep_work.set"
	CommandStateSet     = "item.state.set"
	CommandTitleSet     = "item.title.set"
	CommandEdit         = "item.edit"
	CommandBlockerAdd   = "item.blocker.add"
	CommandBlockerClear = "item.blocker.clear"
	// CommandFollowUpDone records that a follow-up was sent or dropped.
	CommandFollowUpDone = "item.follow_up.done"
	// CommandOwnerSet gives an item another owner.
	CommandOwnerSet = "item.owner.set"
)

type ManifestCommand struct {
	ID               string          `json:"id"`
	ProtocolVersion  int             `json:"protocol_version"`
	Type             string          `json:"type"`
	ItemID           string          `json:"item_id"`
	ExpectedRevision *uint64         `json:"expected_revision"`
	Actor            string          `json:"actor"`
	For              string          `json:"for,omitempty"`
	Cause            string          `json:"cause,omitempty"`
	Labels           []string        `json:"labels,omitempty"`
	DeepWork         *bool           `json:"deep_work,omitempty"`
	TargetState      string          `json:"target_state,omitempty"`
	Title            string          `json:"title,omitempty"`
	Owner            string          `json:"owner,omitempty"`
	Edit             *MetadataEdit   `json:"edit,omitempty"`
	EventType        string          `json:"event_type,omitempty"`
	Force            bool            `json:"force,omitempty"`
	MaxActive        int             `json:"max_active,omitempty"`
	Resolution       string          `json:"resolution,omitempty"`
	Blockers         []model.Blocker `json:"blockers,omitempty"`
	BlockerID        string          `json:"blocker_id,omitempty"`
	// ClearCause is why the daemon clears a blocker; empty is a manual clear.
	ClearCause string `json:"clear_cause,omitempty"`
	// DropFollowUp clears blockers without sending their follow-ups.
	DropFollowUp bool `json:"drop_follow_up,omitempty"`
	// FollowUpID, FollowUpOutcome (sent or dropped) and Reason settle a
	// follow-up.
	FollowUpID      string    `json:"follow_up_id,omitempty"`
	FollowUpOutcome string    `json:"follow_up_outcome,omitempty"`
	Reason          string    `json:"reason,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

type CanonicalManifest struct {
	Manifest model.Manifest `json:"manifest"`
	Revision uint64         `json:"revision"`
}

type ManifestCommandResult struct {
	CommandID   string         `json:"command_id"`
	Manifest    model.Manifest `json:"manifest"`
	Revision    uint64         `json:"revision"`
	Changed     bool           `json:"changed"`
	Events      []DomainEvent  `json:"events"`
	Duplicate   bool           `json:"duplicate,omitempty"`
	CommittedAt time.Time      `json:"committed_at"`
}

type ActionabilityQueueOptions struct {
	Strategy   string          `json:"strategy"`
	LabelRules map[string]bool `json:"label_rules,omitempty"`
}

type ActionabilityQueueCandidate struct {
	Manifest model.Manifest    `json:"manifest"`
	Activity AttentionActivity `json:"activity"`
	Rank     int               `json:"rank"`
}

type ActionabilityQueueResult struct {
	Strategy   string                        `json:"strategy"`
	Candidates []ActionabilityQueueCandidate `json:"candidates"`
}

type ActionabilitySelection struct {
	Found           bool   `json:"found"`
	Index           int    `json:"index"`
	WorkItemID      string `json:"work_item_id,omitempty"`
	CurrentInQueue  bool   `json:"current_in_queue"`
	Wrapped         bool   `json:"wrapped"`
	TerminalSession string `json:"terminal_session,omitempty"`
}

type ManifestCommandQueueRequest struct {
	Command ManifestCommand           `json:"command"`
	Queue   ActionabilityQueueOptions `json:"queue"`
}

type ManifestCommandQueueResult struct {
	Command   ManifestCommandResult    `json:"command"`
	Queue     ActionabilityQueueResult `json:"queue"`
	Selection ActionabilitySelection   `json:"selection"`
}

type domainCommandOutcome struct {
	Command      ManifestCommand            `json:"command"`
	Result       ManifestCommandResult      `json:"result"`
	QueueOptions *ActionabilityQueueOptions `json:"queue_options,omitempty"`
	Queue        *ActionabilityQueueResult  `json:"queue,omitempty"`
}

type pendingNativeWrite struct {
	CommandID                 string         `json:"command_id"`
	Sequence                  uint64         `json:"sequence"`
	Operation                 string         `json:"operation,omitempty"`
	Manifest                  model.Manifest `json:"manifest"`
	DescriptionDigest         string         `json:"description_digest,omitempty"`
	PreviousDescriptionDigest string         `json:"previous_description_digest,omitempty"`
}

// commandOrigin completes and checks who a command is from: a principal, or
// wi acting on its own; an absent actor is the operator.
func commandOrigin(actor, forUser, cause string) (model.Origin, error) {
	origin := model.Origin{Actor: actor, For: forUser, Cause: cause}
	if origin.Actor == model.SystemActor {
		return origin, nil
	}
	if err := origin.Validate(); err != nil {
		return model.Origin{}, err
	}
	return model.ActingOrigin(model.WithOrigin(context.Background(), origin)), nil
}

func (d *Database) CanonicalManifest(itemID string) (CanonicalManifest, error) {
	if !model.ValidID(itemID) {
		return CanonicalManifest{}, fmt.Errorf("invalid work item id %q", itemID)
	}
	var result CanonicalManifest
	resolved := false
	err := d.db.View(func(tx *bolt.Tx) error {
		projection := tx.Bucket(bucketProjections).Bucket([]byte(ManifestProjection))
		if projection == nil || projection.Get([]byte(itemID)) == nil {
			return store.ErrNotFound
		}
		stored := projection.Get([]byte(itemID))
		result.Revision = decodeUint64(tx.Bucket(bucketRevisions).Get([]byte(itemID)))
		// One item does not bring the whole snapshot up to date, but uses
		// what it holds of it.
		snapshot := d.manifests.latest.Load()
		if entry := snapshot.find(itemID); entry != nil && bytes.Equal(entry.raw, stored) {
			result.Manifest = entry.manifest.Clone()
			resolved = entry.err == nil && snapshot.txid == tx.ID()
			return nil
		}
		return json.Unmarshal(stored, &result.Manifest)
	})
	if err == nil && !resolved {
		err = d.resolveRepository(&result.Manifest.Repository)
	}
	return result, err
}

func (d *Database) ExecuteManifestCommand(command ManifestCommand) (ManifestCommandResult, error) {
	result, _, err := d.executeManifestCommand(command, nil)
	return result, err
}

func (d *Database) ExecuteManifestCommandWithQueue(command ManifestCommand, options ActionabilityQueueOptions) (ManifestCommandQueueResult, error) {
	result, queue, err := d.executeManifestCommand(command, &options)
	return ManifestCommandQueueResult{Command: result, Queue: queue, Selection: SelectActionability(queue, command.ItemID)}, err
}

func (d *Database) executeManifestCommand(command ManifestCommand, queueOptions *ActionabilityQueueOptions) (ManifestCommandResult, ActionabilityQueueResult, error) {
	if command.ID == "" || !model.ValidID(command.ItemID) || command.ExpectedRevision == nil {
		return ManifestCommandResult{}, ActionabilityQueueResult{}, errors.New("command id, item id, and expected revision are required")
	}
	if compactIdentifier(command.ID, 200) != command.ID {
		return ManifestCommandResult{}, ActionabilityQueueResult{}, errors.New("command id is invalid")
	}
	if command.ProtocolVersion != ProtocolVersion {
		return ManifestCommandResult{}, ActionabilityQueueResult{}, fmt.Errorf("unsupported command protocol %d", command.ProtocolVersion)
	}
	origin, err := commandOrigin(command.Actor, command.For, command.Cause)
	if err != nil {
		return ManifestCommandResult{}, ActionabilityQueueResult{}, err
	}
	command.Actor, command.For, command.Cause = origin.Actor, origin.For, origin.Cause
	if command.CreatedAt.IsZero() {
		command.CreatedAt = time.Now().UTC()
	}
	var result ManifestCommandResult
	var queue ActionabilityQueueResult
	err = d.db.Update(func(tx *bolt.Tx) error {
		outcomes := tx.Bucket(bucketDomainCommands)
		if encoded := outcomes.Get([]byte(command.ID)); encoded != nil {
			var outcome domainCommandOutcome
			if err := json.Unmarshal(encoded, &outcome); err != nil {
				return err
			}
			if !sameManifestCommand(outcome.Command, command) {
				return fmt.Errorf("command id %s was already used with different input", command.ID)
			}
			if queueOptions == nil && outcome.QueueOptions != nil {
				return fmt.Errorf("command id %s was already used with queue input", command.ID)
			}
			result = outcome.Result
			result.Duplicate = true
			if queueOptions != nil {
				if outcome.QueueOptions == nil || !sameActionabilityQueueOptions(*outcome.QueueOptions, *queueOptions) {
					return fmt.Errorf("command id %s was already used with different queue input", command.ID)
				}
				if outcome.Queue == nil {
					return fmt.Errorf("command id %s has no stored actionability queue", command.ID)
				}
				queue = *outcome.Queue
			}
			return nil
		}
		if err := receiptExpiredTx(tx, command.ID); err != nil {
			return err
		}
		projection, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(ManifestProjection))
		if err != nil {
			return err
		}
		encodedManifest := projection.Get([]byte(command.ItemID))
		if encodedManifest == nil {
			return store.ErrNotFound
		}
		var manifest model.Manifest
		if err := json.Unmarshal(encodedManifest, &manifest); err != nil {
			return err
		}
		wasClosed := manifest.State == model.StateClosed
		revisions := tx.Bucket(bucketRevisions)
		revision := decodeUint64(revisions.Get([]byte(command.ItemID)))
		if revision != *command.ExpectedRevision {
			return apperr.Stalef("item revision conflict: expected %d, current %d", *command.ExpectedRevision, revision)
		}
		allManifests, err := d.manifestsTx(tx, nil)
		if err != nil {
			return err
		}
		pendingEvents, changed, err := applyManifestCommand(command, &manifest, allManifests)
		if err != nil {
			return err
		}
		result = ManifestCommandResult{CommandID: command.ID, Manifest: manifest, Revision: revision, Changed: changed, Events: []DomainEvent{}, CommittedAt: time.Now().UTC()}
		if changed {
			events, newRevision, err := commitManifestEvents(tx, manifest, command.ID, model.Origin{Actor: command.Actor, For: command.For, Cause: command.Cause}, command.CreatedAt, pendingEvents)
			if err != nil {
				return err
			}
			result.Events = events
			result.Manifest = manifest
			result.Revision = newRevision
		}
		if changed && !wasClosed && manifest.State == model.StateClosed {
			if err := pruneAPIMessagesTx(tx, manifest.ID, true); err != nil {
				return err
			}
		}
		if command.Type == CommandEdit && command.Edit != nil && command.Edit.DescriptionDigest != "" && command.Edit.DescriptionDigest != command.Edit.PreviousDescriptionDigest {
			write := pendingNativeWrite{CommandID: command.ID, Operation: "edit-description", Manifest: manifest, DescriptionDigest: command.Edit.DescriptionDigest, PreviousDescriptionDigest: command.Edit.PreviousDescriptionDigest}
			encoded, err := json.Marshal(write)
			if err != nil {
				return err
			}
			if err := tx.Bucket(bucketPendingWrites).Put([]byte(command.ID), encoded); err != nil {
				return err
			}
		}
		if queueOptions != nil {
			queue, err = d.actionabilityQueueFromTransaction(tx, *queueOptions)
			if err != nil {
				return err
			}
		}
		stored := result
		stored.Duplicate = false
		var storedQueue *ActionabilityQueueResult
		var storedQueueOptions *ActionabilityQueueOptions
		if queueOptions != nil {
			copy := queue
			storedQueue = &copy
			optionsCopy := *queueOptions
			storedQueueOptions = &optionsCopy
		}
		encodedResult, err := json.Marshal(domainCommandOutcome{Command: command, Result: stored, QueueOptions: storedQueueOptions, Queue: storedQueue})
		if err != nil {
			return err
		}
		return outcomes.Put([]byte(command.ID), encodedResult)
	})
	if err != nil {
		return ManifestCommandResult{}, ActionabilityQueueResult{}, err
	}
	d.changes.record(command.ItemID)
	return result, queue, nil
}

type commandEvent struct {
	Type    string
	Payload json.RawMessage
}

func applyManifestCommand(command ManifestCommand, manifest *model.Manifest, allManifests []model.Manifest) ([]commandEvent, bool, error) {
	now := command.CreatedAt.UTC()
	pending := []commandEvent{}
	appendEvent := func(eventType string, data map[string]any) {
		payload, _ := json.Marshal(data)
		pending = append(pending, commandEvent{Type: eventType, Payload: payload})
	}
	switch command.Type {
	case CommandEdit:
		if command.Edit != nil && command.Edit.Upstream != nil {
			candidate := *manifest
			candidate.Upstream = command.Edit.Upstream
			if _, err := model.UpstreamBranch(candidate, upstreamManifestLookup(allManifests)); err != nil {
				return nil, false, err
			}
		}
		fields, err := applyMetadataEdit(command.Edit, manifest)
		if err != nil {
			return nil, false, err
		}
		if len(fields) == 0 {
			return pending, false, nil
		}
		data := map[string]any{"fields": fields}
		for _, field := range fields {
			switch field {
			case "upstream":
				data[field] = manifest.Upstream
			case "title":
				data[field] = manifest.Title
			case "labels":
				data[field] = manifest.Labels
			case "deep_work":
				data[field] = manifest.DeepWork
			case "environment":
				data[field] = manifest.Environment
			case "description":
				data["description_digest"] = command.Edit.DescriptionDigest
			}
		}
		appendEvent("work_item.edited", data)
	case CommandOwnerSet:
		owner := strings.TrimSpace(command.Owner)
		if !model.ValidPrincipal(owner) {
			return nil, false, fmt.Errorf("invalid owner %q", command.Owner)
		}
		if owner == model.ItemPrincipal(manifest.ID) {
			return nil, false, fmt.Errorf("an item cannot own itself")
		}
		if owner == manifest.OwnerPrincipal() {
			return pending, false, nil
		}
		appendEvent("work_item.owner_set", map[string]any{"from": manifest.OwnerPrincipal(), "to": owner})
		manifest.Owner = owner
	case CommandTitleSet:
		title := strings.TrimSpace(command.Title)
		if title == "" || len(title) > 512 || !utf8.ValidString(title) || strings.IndexFunc(title, unicode.IsControl) >= 0 {
			return nil, false, fmt.Errorf("a single-line title of up to 512 bytes is required")
		}
		if title == manifest.Title {
			return pending, false, nil
		}
		manifest.Title = title
		appendEvent("work_item.title_set", map[string]any{"title": title})
	case CommandLabelsAdd:
		updated, changed, err := model.AddLabels(manifest.Labels, command.Labels...)
		if err != nil {
			return nil, false, err
		}
		if len(changed) == 0 {
			return pending, false, nil
		}
		manifest.Labels = updated
		for _, label := range changed {
			appendEvent("label.added", map[string]any{"label": label})
		}
	case CommandLabelsRemove:
		updated, changed, err := model.RemoveLabels(manifest.Labels, command.Labels...)
		if err != nil {
			return nil, false, err
		}
		if len(changed) == 0 {
			return pending, false, nil
		}
		manifest.Labels = updated
		for _, label := range changed {
			appendEvent("label.removed", map[string]any{"label": label})
		}
	case CommandDeepWorkSet:
		if command.DeepWork == nil {
			return nil, false, errors.New("deep_work is required")
		}
		if manifest.DeepWork == *command.DeepWork {
			return pending, false, nil
		}
		manifest.DeepWork = *command.DeepWork
		eventType := "deep_work.cleared"
		if *command.DeepWork {
			eventType = "deep_work.set"
		}
		appendEvent(eventType, map[string]any{"deep_work": *command.DeepWork})
	case CommandBlockerAdd:
		if err := applyBlockerAddCommand(command, manifest, allManifests, appendEvent); err != nil {
			return nil, false, err
		}
		if len(pending) == 0 {
			return pending, false, nil
		}
	case CommandBlockerClear:
		if err := applyBlockerClearCommand(command, manifest, appendEvent); err != nil {
			return nil, false, err
		}
		if len(pending) == 0 {
			return pending, false, nil
		}
	case CommandFollowUpDone:
		if err := applyFollowUpDoneCommand(command, manifest, appendEvent); err != nil {
			return nil, false, err
		}
		if len(pending) == 0 {
			return pending, false, nil
		}
	case CommandStateSet:
		if err := applyStateSetCommand(command, manifest, allManifests, appendEvent); err != nil {
			return nil, false, err
		}
		if len(pending) == 0 {
			return pending, false, nil
		}
		manifest.StateChangedAt = now
	default:
		return nil, false, fmt.Errorf("unsupported manifest command %q", command.Type)
	}
	manifest.UpdatedAt = now
	return pending, true, nil
}

func (d *Database) ActionabilityQueue(options ActionabilityQueueOptions) (ActionabilityQueueResult, error) {
	var result ActionabilityQueueResult
	err := d.db.View(func(tx *bolt.Tx) error {
		var err error
		result, err = d.actionabilityQueueFromTransaction(tx, options)
		return err
	})
	return result, err
}

func (d *Database) actionabilityQueueFromTransaction(tx *bolt.Tx, options ActionabilityQueueOptions) (ActionabilityQueueResult, error) {
	projection := tx.Bucket(bucketProjections)
	observationsBucket := projection.Bucket([]byte(AgentObservationProjection))
	if projection.Bucket([]byte(ManifestProjection)) == nil {
		return ActionabilityQueueResult{}, errors.New("manifest projection is unavailable")
	}
	// Only active items are queued, or at work for one that is.
	manifests, err := d.manifestsTx(tx, func(m *model.Manifest) bool { return m.State == model.StateActive })
	if err != nil {
		return ActionabilityQueueResult{}, err
	}
	sort.SliceStable(manifests, func(i, j int) bool {
		if manifests[i].DeepWork != manifests[j].DeepWork {
			return manifests[i].DeepWork
		}
		if !manifests[i].StateChangedAt.Equal(manifests[j].StateChangedAt) {
			return manifests[i].StateChangedAt.Before(manifests[j].StateChangedAt)
		}
		return manifests[i].ID < manifests[j].ID
	})
	now := time.Now()
	working, err := workingItems(manifests, observationsBucket)
	if err != nil {
		return ActionabilityQueueResult{}, err
	}
	projected := map[string]ActionabilityQueueCandidate{}
	candidates := []priority.Candidate{}
	for _, manifest := range manifests {
		// A delegated item's owner, another item's agent, follows it up.
		if manifest.State != model.StateActive || manifest.Delegated() || !matchesCanonicalLabels(manifest.Labels, options.LabelRules) || observationsBucket == nil {
			continue
		}
		encoded := observationsBucket.Get([]byte(manifest.ID))
		if encoded == nil {
			continue
		}
		var observation AgentObservation
		if err := json.Unmarshal(encoded, &observation); err != nil {
			return ActionabilityQueueResult{}, err
		}
		if observation.Status == "" || observation.Status == "busy" || observation.Status == "problem" || observation.Worktree != nil && observation.Worktree.Status == "problem" {
			continue
		}
		// An idle agent waiting on background work or on working
		// delegations is re-activated when they end: it is at work.
		if working[manifest.ID] {
			continue
		}
		// Read markers are written by commands in this transaction; the
		// observation copy only catches up on the next reconcile.
		markers, _, err := readAttentionActivityTx(tx, manifest.ID)
		if err != nil {
			return ActionabilityQueueResult{}, err
		}
		observation.Activity.LastReadAt = laterTime(observation.Activity.LastReadAt, markers.LastReadAt)
		observation.Activity.LastUnreadAt = laterTime(observation.Activity.LastUnreadAt, markers.LastUnreadAt)
		observation.Activity.LastDeferredAt = laterTime(observation.Activity.LastDeferredAt, markers.LastDeferredAt)
		blocked := manifest.Waiting(now)
		unread := priority.Unread(observation.Activity.LastCompletedAt, observation.Activity.LastReadAt, observation.Activity.LastUnreadAt)
		if !priority.Eligible(blocked, unread) {
			continue
		}
		baseOrder := len(candidates)
		candidate := priority.Candidate{ID: manifest.ID, DeepWork: manifest.DeepWork, BaseOrder: baseOrder, StateChangedAt: manifest.StateChangedAt, LastRequestedAt: observation.Activity.LastRequestedAt, LastCompletedAt: observation.Activity.LastCompletedAt, LastDeferredAt: observation.Activity.LastDeferredAt, Waiting: blocked, Unread: unread}
		candidates = append(candidates, candidate)
		projected[manifest.ID] = ActionabilityQueueCandidate{Manifest: manifest, Activity: observation.Activity}
	}
	ranked, err := priority.Rank(options.Strategy, candidates)
	if err != nil {
		return ActionabilityQueueResult{}, err
	}
	strategy := strings.TrimSpace(options.Strategy)
	if strategy == "" {
		strategy = priority.DefaultStrategy
	}
	result := ActionabilityQueueResult{Strategy: strategy, Candidates: make([]ActionabilityQueueCandidate, 0, len(ranked))}
	for index, candidate := range ranked {
		value := projected[candidate.ID]
		value.Rank = index + 1
		result.Candidates = append(result.Candidates, value)
	}
	return result, nil
}

// workingItems reports which active items are at work: their agent busy and
// not asking, waiting on background work, or owning an active delegation
// that is at work.
func workingItems(manifests []model.Manifest, observations *bolt.Bucket) (map[string]bool, error) {
	self := map[string]bool{}
	delegations := map[string][]string{}
	for _, manifest := range manifests {
		if manifest.State != model.StateActive {
			continue
		}
		if owner := model.PrincipalItem(manifest.Owner); owner != "" {
			delegations[owner] = append(delegations[owner], manifest.ID)
		}
		if observations == nil {
			continue
		}
		encoded := observations.Get([]byte(manifest.ID))
		if encoded == nil {
			continue
		}
		var observation AgentObservation
		if err := json.Unmarshal(encoded, &observation); err != nil {
			return nil, err
		}
		asking := observation.Runtime != nil && observation.Runtime.Readiness == "waiting_input"
		self[manifest.ID] = observation.Status == "busy" && !asking || observation.Status == "idle" && observation.BackgroundTasks > 0
	}
	result := map[string]bool{}
	var at func(id string, depth int) bool
	at = func(id string, depth int) bool {
		if self[id] {
			return true
		}
		if depth >= 8 {
			return false
		}
		for _, delegation := range delegations[id] {
			if at(delegation, depth+1) {
				return true
			}
		}
		return false
	}
	for id := range delegations {
		result[id] = at(id, 0)
	}
	for id, busy := range self {
		result[id] = result[id] || busy
	}
	return result, nil
}

func SelectActionability(queue ActionabilityQueueResult, currentItemID string) ActionabilitySelection {
	if len(queue.Candidates) == 0 {
		return ActionabilitySelection{}
	}
	index, currentInQueue := 0, false
	for candidateIndex, candidate := range queue.Candidates {
		if candidate.Manifest.ID == currentItemID {
			index = (candidateIndex + 1) % len(queue.Candidates)
			currentInQueue = true
			break
		}
	}
	candidate := queue.Candidates[index]
	return ActionabilitySelection{Found: true, Index: index, WorkItemID: candidate.Manifest.ID, CurrentInQueue: currentInQueue, Wrapped: currentInQueue && index == 0, TerminalSession: candidate.Manifest.TerminalSessionName()}
}

func matchesCanonicalLabels(labels []string, rules map[string]bool) bool {
	for label, include := range rules {
		if model.HasLabel(labels, label) != include {
			return false
		}
	}
	return true
}

func applyStateSetCommand(command ManifestCommand, manifest *model.Manifest, all []model.Manifest, appendEvent func(string, map[string]any)) error {
	target := command.TargetState
	if target != model.StateBacklog && target != model.StateActive && target != model.StateClosed {
		return fmt.Errorf("invalid state %q; expected backlog, active, or closed", target)
	}
	if command.Resolution != "" && target != model.StateClosed {
		return fmt.Errorf("a resolution is only valid when closing an item")
	}
	previous := manifest.State
	if previous == target {
		return nil
	}
	if previous == model.StateClosed {
		if target != model.StateBacklog {
			return fmt.Errorf("work item %s is closed; reopen it to backlog before changing it", manifest.ID)
		}
		slug, err := uniqueCanonicalSlug(model.Slugify(manifest.Title), manifest.ID, all)
		if err != nil {
			return err
		}
		previousResolution := manifest.Resolution
		manifest.Slug, manifest.State, manifest.Resolution, manifest.ClosedSlug = slug, model.StateBacklog, "", ""
		appendEvent("work_item.state_set", map[string]any{"previous_state": previous, "new_state": manifest.State, "slug": slug, "previous_resolution": previousResolution, "workspace_unchanged": true})
		return nil
	}
	if target == model.StateClosed {
		resolution := command.Resolution
		if resolution == "" {
			resolution = model.ResolutionCompleted
		}
		if !model.ValidResolution(resolution) {
			return fmt.Errorf("invalid resolution %q; expected completed, abandoned, or superseded", resolution)
		}
		clearAllBlockers(manifest, BlockerClearedClosed, command.CreatedAt.UTC(), appendEvent)
		dropFollowUps(manifest, "item closed", appendEvent)
		previousSlug := manifest.Slug
		manifest.State, manifest.Slug, manifest.Resolution = model.StateClosed, "", resolution
		if previousSlug != "" {
			manifest.ClosedSlug = previousSlug
		}
		appendEvent("work_item.state_set", map[string]any{"previous_state": previous, "new_state": manifest.State, "previous_slug": previousSlug, "resolution": resolution, "workspace_unchanged": true})
		return nil
	}
	valid := target == model.StateActive && previous == model.StateBacklog ||
		target == model.StateBacklog && previous == model.StateActive
	if !valid {
		return fmt.Errorf("invalid state transition %s -> %s", previous, target)
	}
	active, activeIDs := canonicalDeepWorkCapacity(all)
	if command.MaxActive < 0 {
		command.MaxActive = 0
	}
	if manifest.DeepWork && previous == model.StateBacklog && target == model.StateActive && active >= command.MaxActive && !command.Force {
		return fmt.Errorf("cannot activate %q. Deep work active limit reached: %d/%d. Currently active: %s. Use --force to activate this work item anyway", manifest.Title, active, command.MaxActive, strings.Join(activeIDs, ", "))
	}
	manifest.State = target
	eventType := command.EventType
	if eventType == "" {
		eventType = "work_item.state_set"
	}
	if eventType != "work_item.state_set" && eventType != "work_item.started" && eventType != "work_item.resumed" {
		return fmt.Errorf("unsupported state event type %q", eventType)
	}
	data := map[string]any{"previous_state": previous, "new_state": target, "deep_work": manifest.DeepWork, "active_before": active, "limit": command.MaxActive, "forced": command.Force}
	if eventType == "work_item.state_set" {
		data["workspace_unchanged"] = true
	}
	if command.Force && manifest.DeepWork && previous == model.StateBacklog {
		appendEvent("deep_work_limit.overridden", data)
	}
	appendEvent(eventType, data)
	return nil
}

func canonicalDeepWorkCapacity(manifests []model.Manifest) (int, []string) {
	active, ids := 0, []string{}
	for _, manifest := range manifests {
		if manifest.DeepWork && manifest.State == model.StateActive {
			active++
			ids = append(ids, manifest.ID)
		}
	}
	sort.Strings(ids)
	return active, ids
}

func uniqueCanonicalSlug(base, itemID string, manifests []model.Manifest) (string, error) {
	used := map[string]bool{}
	for _, manifest := range manifests {
		if manifest.ID != itemID && manifest.State != model.StateClosed && manifest.Slug != "" {
			used[manifest.Slug] = true
		}
	}
	if base == "" {
		base = "item"
	}
	if !used[base] {
		return base, nil
	}
	for index := 2; index <= 10000; index++ {
		suffix := fmt.Sprintf("-%d", index)
		limit := model.MaxSlugLength - len(suffix)
		candidate := strings.Trim(base[:min(len(base), limit)], "-") + suffix
		if !used[candidate] {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("could not allocate a unique slug for %q", base)
}

func sameActionabilityQueueOptions(left, right ActionabilityQueueOptions) bool {
	leftBytes, leftErr := json.Marshal(left)
	rightBytes, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && string(leftBytes) == string(rightBytes)
}

func sameManifestCommand(left, right ManifestCommand) bool {
	leftBytes, leftErr := json.Marshal(left)
	rightBytes, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && string(leftBytes) == string(rightBytes)
}

func domainEventID(commandID string, index int) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", commandID, index)))
	return "event-" + hex.EncodeToString(digest[:16])
}

func (d *Database) PendingNativeWrites() ([]pendingNativeWrite, error) {
	pending := []pendingNativeWrite{}
	err := d.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketPendingWrites).ForEach(func(_, value []byte) error {
			var write pendingNativeWrite
			if err := json.Unmarshal(value, &write); err != nil {
				return err
			}
			pending = append(pending, write)
			return nil
		})
	})
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].Sequence == pending[j].Sequence {
			return pending[i].CommandID < pending[j].CommandID
		}
		return pending[i].Sequence < pending[j].Sequence
	})
	return pending, err
}

func (d *Database) ClearPendingNativeWrite(commandID string) error {
	return d.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(bucketPendingWrites).Delete([]byte(commandID)) })
}
