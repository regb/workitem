package daemonapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

const (
	// blockerTick is how often the daemon looks for agents stopped on a usage
	// limit, usage blockers to clear and follow-ups to send.
	blockerTick = 5 * time.Second
	// usageRetry is when a usage blocker is retried if the provider's usage
	// shows no exhausted window, so its reset is unknown: the data may be
	// stale, or the limit is one the provider does not report.
	usageRetry = 15 * time.Minute
	// usageUnknownRetry is when a usage blocker is retried if no usage check
	// reports its provider: without the usage plugin, or for a provider it
	// does not know. Each retry costs at most one refused prompt.
	usageUnknownRetry = time.Hour
	// usageResetMargin is how long after a reported reset a usage blocker
	// still waits: a notice names its reset to the minute, and a provider's
	// limit can lift a little after the time it reports.
	usageResetMargin = 2 * time.Minute
	// followUpClient is the client the daemon sends follow-ups as when no
	// client holds control.
	followUpClient = "wi-follow-up"
)

// blockerLoop runs the daemon's blocker automation.
func (s *Server) blockerLoop() {
	defer s.callbacks.Done()
	ticker := time.NewTicker(blockerTick)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.runBlockers(time.Now().UTC())
		}
	}
}

// runBlockers sets usage blockers on agents stopped on a usage limit, clears
// the ones whose quota is back, and sends the follow-ups of items that no
// longer wait.
func (s *Server) runBlockers(now time.Time) {
	database := s.Core.Database()
	manifests, err := database.ListManifests()
	if err != nil {
		fmt.Fprintf(os.Stderr, "wi: list items for blockers: %v\n", err)
		return
	}
	observations, err := database.ListProjection(coordinator.AgentObservationProjection)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wi: read agent observations: %v\n", err)
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
	defer cancel()
	usageBlocked := false
	for _, m := range manifests {
		if m.State != model.StateActive {
			continue
		}
		var observation coordinator.AgentObservation
		if raw, ok := observations[m.ID]; ok {
			_ = json.Unmarshal(raw, &observation)
		}
		usage := usageBlocker(m)
		switch {
		case usage != nil:
			s.clearUsageBlocker(ctx, m, *usage, now)
			usageBlocked = true
		case len(m.FollowUps) > 0 && !m.Waiting(now):
			// Before a new usage blocker: the agent still shows the failure
			// its follow-up is about to continue.
			s.sendFollowUps(ctx, m.ID, now)
		case observation.Status == "problem" && observation.FailureReason == "usage_limit":
			s.blockOnUsage(ctx, m, observation, now)
			usageBlocked = true
		}
	}
	s.usage.blocked.Store(usageBlocked)
}

// usageBlocker is the item's usage blocker, if it has one.
func usageBlocker(m model.Manifest) *model.Blocker {
	for _, b := range m.Blockers {
		if b.Kind == model.BlockerUsage {
			return &b
		}
	}
	return nil
}

// blockOnUsage makes an item whose agent stopped on a usage limit wait for
// its provider's quota. The command ID names the failure, so a usage
// blocker the operator cleared is not set again for the same failure.
func (s *Server) blockOnUsage(ctx context.Context, m model.Manifest, observation coordinator.AgentObservation, now time.Time) {
	failedAt := now
	if at := observation.Activity.LastCompletedAt; at != nil {
		failedAt = *at
	} else if at := observation.LastActivityAt; at != nil {
		failedAt = *at
	}
	// The driver names whose quota ran out; without it, the blocker waits
	// on no provider and is retried after an hour. The item's profile
	// names the account whose quota it is, if it names one: only that
	// account's quota then says when the item may go on.
	provider := observation.FailureProvider
	account := ""
	if provider != "" && s.App != nil {
		if id := s.App.ItemAccount(m); id != "" {
			// An agent names the provider whose limit it hit as the usage
			// plugin does, which an account's provider declares.
			if accountProvider, _, err := model.ParseAccountID(id); err == nil {
				for _, support := range agentdriver.ProviderDrivers(accountProvider) {
					if support.UsageProvider == provider {
						account = id
					}
				}
			}
		}
	}
	blocker := model.Blocker{Kind: model.BlockerUsage, Provider: provider, Account: account, FollowUp: s.Config.Agent.UsageLimitMessage}
	retry := usageRetryAt(now, s.cachedQuota(provider, account), s.noticeReset(ctx, m.ID, provider, now))
	blocker.Until = &retry
	revision, err := s.canonical(ctx, m.ID, 0)
	if err != nil {
		return
	}
	command := coordinator.ManifestCommand{ID: "usage-limit-" + m.ID + "-" + strconv.FormatInt(failedAt.UnixNano(), 10), ProtocolVersion: coordinator.ProtocolVersion, Type: coordinator.CommandBlockerAdd, ItemID: m.ID, ExpectedRevision: &revision.Revision, Actor: model.SystemActor, Blockers: []model.Blocker{blocker}, CreatedAt: now}
	if _, err := s.executeCurrentCommand(ctx, command); err != nil && !strings.Contains(err.Error(), "already used") {
		fmt.Fprintf(os.Stderr, "wi: set usage blocker on %s: %v\n", m.ID, err)
	}
}

// usageRetryAt is when a usage blocker set now is first retried. The reset
// the agent's own limit notice names is the limit that stopped it, so the
// blocker waits for it whatever the provider's usage reads; a later reset
// of an exhausted window the provider reports waits longer. Without either,
// the blocker is retried after a while.
func usageRetryAt(now time.Time, quota *v1.UsageQuota, notice *time.Time) time.Time {
	var reset *time.Time
	if quota != nil {
		if _, at := quotaAvailability(quota); at != nil && at.After(now) {
			reset = at
		}
	}
	if notice != nil && notice.After(now) && (reset == nil || notice.After(*reset)) {
		reset = notice
	}
	switch {
	case reset != nil:
		return reset.Add(usageResetMargin)
	case quota != nil:
		return now.Add(usageRetry)
	default:
		return now.Add(usageUnknownRetry)
	}
}

// noticeReset is the reset the agent's latest usage limit notice for the
// provider names, when its driver reads one and it is still ahead.
func (s *Server) noticeReset(ctx context.Context, itemID, provider string, now time.Time) *time.Time {
	if provider == "" {
		return nil
	}
	page, err := s.App.ConversationHistoryPage(ctx, resolve(itemID), "", "")
	if err != nil {
		return nil
	}
	for i := len(page.Messages) - 1; i >= 0; i-- {
		message := page.Messages[i]
		if message.UsageProvider != provider {
			continue
		}
		at, err := time.Parse(time.RFC3339, message.UsageResetsAt)
		if err != nil || !at.After(now) {
			return nil
		}
		return &at
	}
	return nil
}

// clearUsageBlocker clears a usage blocker once its provider allows work
// again. A blocker with a reset time waits for it and then for a usage
// check made after it; one without waits for any check made after it was
// set. A blocker whose provider reports no usage waits for its reset time,
// or for the operator when it has none.
func (s *Server) clearUsageBlocker(ctx context.Context, m model.Manifest, blocker model.Blocker, now time.Time) {
	if blocker.Until != nil && blocker.Until.After(now) {
		return
	}
	since := blocker.CreatedAt
	if blocker.Until != nil {
		since = *blocker.Until
	}
	cause := ""
	quota, checkedAt, checked := s.cachedQuotaAt(blocker.Provider, blocker.Account)
	switch {
	case !checked:
		// The daemon has not checked usage since it started.
		s.usage.mu.Lock()
		s.startUsageCheck(false)
		s.usage.mu.Unlock()
		return
	case quota == nil && blocker.Until != nil:
		cause = coordinator.BlockerClearedExpired
	case quota == nil:
		return
	case checkedAt.Before(since):
		// Ask for a check now rather than at the next interval.
		s.usage.mu.Lock()
		s.startUsageCheck(true)
		s.usage.mu.Unlock()
		return
	default:
		if available, _ := quotaAvailability(quota); !available {
			return
		}
		cause = coordinator.BlockerClearedUsageAvailable
	}
	revision, err := s.canonical(ctx, m.ID, 0)
	if err != nil {
		return
	}
	command := coordinator.ManifestCommand{ID: "usage-clear-" + blocker.ID, ProtocolVersion: coordinator.ProtocolVersion, Type: coordinator.CommandBlockerClear, ItemID: m.ID, ExpectedRevision: &revision.Revision, Actor: model.SystemActor, BlockerID: blocker.ID, ClearCause: cause, CreatedAt: now}
	if _, err := s.executeCurrentCommand(ctx, command); err != nil && !strings.Contains(err.Error(), "has no blocker") {
		fmt.Fprintf(os.Stderr, "wi: clear usage blocker on %s: %v\n", m.ID, err)
	}
}

// sendFollowUps sends an item's follow-ups, in the order their blockers
// cleared, as messages from the operator. A follow-up whose item was
// prompted after its blocker was set is dropped: the operator has moved on.
func (s *Server) sendFollowUps(ctx context.Context, itemID string, now time.Time) {
	// Check again under the same lock as API sends and blocker changes:
	// either a new API prompt supersedes the follow-up or the follow-up
	// starts delivery first.
	unlock := s.lock(itemID)
	defer unlock()
	current, err := s.canonical(ctx, itemID, 0)
	if err != nil || current.Manifest.State != model.StateActive || current.Manifest.Waiting(now) {
		return
	}
	requested, err := s.Core.Database().LastPromptAt(itemID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wi: read latest prompt for %s: %v\n", itemID, err)
		return
	}
	for _, followUp := range current.Manifest.FollowUps {
		outcome, reason := coordinator.FollowUpSent, ""
		if requested != nil && requested.After(followUp.BlockedAt) {
			outcome, reason = coordinator.FollowUpDropped, "the item was prompted after the blocker was set"
		} else if err := s.sendFollowUp(ctx, itemID, followUp); err != nil {
			if connect.CodeOf(err) == connect.CodeUnavailable || ctx.Err() != nil {
				return
			}
			outcome, reason = coordinator.FollowUpDropped, err.Error()
			fmt.Fprintf(os.Stderr, "wi: send follow-up %s to %s: %v\n", followUp.ID, itemID, err)
		}
		revision, err := s.canonical(ctx, itemID, 0)
		if err != nil {
			return
		}
		command := coordinator.ManifestCommand{ID: "follow-up-" + followUp.ID, ProtocolVersion: coordinator.ProtocolVersion, Type: coordinator.CommandFollowUpDone, ItemID: itemID, ExpectedRevision: &revision.Revision, Actor: model.SystemActor, FollowUpID: followUp.ID, FollowUpOutcome: outcome, Reason: reason, CreatedAt: time.Now().UTC()}
		if _, err := s.executeCurrentCommand(ctx, command); err != nil {
			fmt.Fprintf(os.Stderr, "wi: record follow-up %s of %s: %v\n", followUp.ID, itemID, err)
			return
		}
	}
}

// sendFollowUp sends one follow-up as the dashboard sends a message,
// starting the agent when it is not running. It acts for the client that
// holds control, if one does, so a follow-up never displaces it. The message
// ID makes a repeated attempt deliver it once.
func (s *Server) sendFollowUp(ctx context.Context, itemID string, followUp model.FollowUp) error {
	// The message is whoever set the blocker's: another item's agent's
	// reaches the agent enveloped and counts as one of its messages.
	actor := followUp.SetBy
	if !model.ValidPrincipal(actor) {
		actor = model.OperatorUser
	}
	ctx, done := s.actOnItself(ctx, itemID, followUpClient, "follow-up", model.Origin{Actor: actor, Cause: "follow-up:" + followUp.ID})
	sent, err := s.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{ItemId: itemID, Text: followUp.Message, ClientMessageId: "follow-up-" + followUp.ID}))
	var job *v1.Job
	if err == nil {
		job = sent.Msg.Job
	}
	done(job)
	return err
}

// cachedQuota is the last usage result for a provider's account, or for
// its own login on the daemon's host when account is empty, if usage
// checks report it.
func (s *Server) cachedQuota(provider, account string) *v1.UsageQuota {
	quota, _, _ := s.cachedQuotaAt(provider, account)
	return quota
}

// cachedQuotaAt is the last usage result for a provider's account (its
// own login when account is empty) and when it was checked, and whether
// usage was checked at all. A quota whose check failed counts as unknown.
func (s *Server) cachedQuotaAt(provider, account string) (*v1.UsageQuota, time.Time, bool) {
	u := &s.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.result == nil {
		return nil, time.Time{}, false
	}
	if provider == "" {
		return nil, time.Time{}, true
	}
	for _, quota := range u.result.Quotas {
		if quota.Provider == provider && quota.AccountName == account && quota.ErrorCode == "" && !quota.Stale {
			return quota, u.checkedAt, true
		}
	}
	return nil, time.Time{}, true
}

// quotaAvailability says whether a quota allows work, and when the last of
// its exhausted windows resets.
func quotaAvailability(quota *v1.UsageQuota) (bool, *time.Time) {
	available := quota.IncludedUsageAllowed == nil || *quota.IncludedUsageAllowed
	var reset *time.Time
	for _, window := range quota.Windows {
		if window.RemainingPercent == nil || *window.RemainingPercent > 0 {
			continue
		}
		available = false
		if window.ResetsAt != nil {
			at := window.ResetsAt.AsTime()
			if reset == nil || at.After(*reset) {
				reset = &at
			}
		}
	}
	return available, reset
}
