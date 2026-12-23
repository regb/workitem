package daemonapi

import (
	"connectrpc.com/connect"
	"context"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/usage"
)

// White-box hooks for the tests of package daemonapi_test, which run against
// an apitest daemon. Each is an internal of the server that such a test
// depends on: a test that uses one checks the server's implementation, not
// only its API.

// Jobs.

type JobRun = jobRun

var (
	TerminalJob = terminalJob
	Partial     = partial
)

func (j *JobRun) Change(change func(*v1.Job)) { j.change(change) }
func (j *JobRun) Phase(phase string)          { j.phase(phase) }

// StartJob runs a job of kind on the server's registry.
func (s *Server) StartJob(kind, item, repo string, run func(context.Context, *JobRun) error) *v1.Job {
	return s.jobs.start(kind, item, repo, run)
}

// StartJobKey runs a job of kind that coalesces with others of its key.
func (s *Server) StartJobKey(kind, key, item, repo string, run func(context.Context, *JobRun) error) *v1.Job {
	return s.jobs.startKey(kind, key, item, repo, run)
}

// JobSnapshot is a job's current state.
func (s *Server) JobSnapshot(id string) (*v1.Job, error) {
	run, err := s.jobs.get(id)
	if err != nil {
		return nil, err
	}
	value, _ := run.snapshot()
	return value, nil
}

// OnJobItemChanged replaces how the registry wakes an item's change readers.
func (s *Server) OnJobItemChanged(changed func(itemID string)) { s.jobs.itemChanged = changed }

// Access.

func (s *Server) Viewable(ctx context.Context, itemIDs []string) []string {
	return s.viewable(ctx, itemIDs)
}
func (s *Server) ViewableJobs(ctx context.Context, jobs []*v1.Job) []*v1.Job {
	return s.viewableJobs(ctx, jobs)
}

// Messages and control.

var MessageCommandID = messageCommandID

func (s *Server) MessageEnvelope(ctx context.Context, itemID, sender string) (model.Envelope, error) {
	return s.messageEnvelope(ctx, itemID, sender)
}
func (s *Server) MessageReceiptResult(receipt coordinator.APIMessageReceipt) (bool, error) {
	return s.messageReceiptResult(receipt)
}
func (s *Server) WaitMessageConfirmation(ctx context.Context, itemID, runtimeID, commandID string) error {
	return s.waitMessageConfirmation(ctx, itemID, runtimeID, commandID)
}

const (
	ScheduleClient = scheduleClient
	FollowUpClient = followUpClient
)

func (s *Server) ActOnItself(ctx context.Context, itemID, client, label string, origin model.Origin) (context.Context, func(job *v1.Job)) {
	return s.actOnItself(ctx, itemID, client, label, origin)
}
func (s *Server) ControlLeaseStarting(ctx context.Context, itemID, leaseID string, takeVacant, start bool) (*model.ControlLease, error) {
	return s.controlLeaseStarting(ctx, itemID, leaseID, takeVacant, start)
}

func (s *Server) ExecuteCurrentCommand(ctx context.Context, command coordinator.ManifestCommand) (coordinator.ManifestCommandResult, error) {
	return s.executeCurrentCommand(ctx, command)
}

// Schedules.

var PartialItem = partialItem

func (s *Server) RunDueSchedules(now time.Time) { s.runDueSchedules(now) }

// Watch.

// SetHeartbeatInterval sets how often the server's Watch streams beat.
func (s *Server) SetHeartbeatInterval(interval time.Duration) { s.heartbeat.Store(int64(interval)) }

// Watchers counts open watch streams.
func (s *Server) Watchers() int {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	return s.watchers
}

// Usage.

const (
	UsageInterval = usageInterval
	UsageIdle     = usageIdle
	UsageFresh    = usageFresh
)

// SetUsageCheck replaces how the server checks usage.
func (s *Server) SetUsageCheck(run func(ctx context.Context, refresh bool) (*v1.GetUsageResponse, error)) {
	s.usage.run = run
}

// SetUsageResult stores result as the usage checked at checkedAt; a nil
// result keeps the stored one.
func (s *Server) SetUsageResult(result *v1.GetUsageResponse, checkedAt time.Time) {
	s.usage.mu.Lock()
	defer s.usage.mu.Unlock()
	if result != nil {
		s.usage.result = result
	}
	s.usage.checkedAt = checkedAt
}

// UsageChecking reports whether a usage check runs.
func (s *Server) UsageChecking() bool {
	s.usage.mu.Lock()
	defer s.usage.mu.Unlock()
	return s.usage.running != nil
}

// SetLastActivity records the API's last use at when.
func (s *Server) SetLastActivity(when time.Time) { s.usage.lastActivity.Store(when.Unix()) }

func (s *Server) MaybeCheckUsage(now time.Time)       { s.maybeCheckUsage(now) }
func (s *Server) UsageSnapshot() *v1.GetUsageResponse { return s.usageSnapshot() }

func (s *Server) RunBlockers(now time.Time) { s.runBlockers(now) }

// UsageRetryAt is when a usage blocker set at now is first retried.
var UsageRetryAt = usageRetryAt

// SetUsagePlugin replaces how the server runs the usage plugin.
func (s *Server) SetUsagePlugin(run func(ctx context.Context, spec plugin.Spec, args []string, set map[string]string) (usage.Snapshot, error)) {
	s.usage.plugin = run
}

// CheckAccountUsage checks each account's usage, given the provider's own
// results.
func (s *Server) CheckAccountUsage(ctx context.Context, defaults []*v1.UsageQuota) []*v1.UsageQuota {
	return s.checkAccountUsage(ctx, plugin.Spec{Name: "usage"}, false, defaults)
}

func (s *Server) BlockOnUsage(ctx context.Context, m model.Manifest, observation coordinator.AgentObservation, now time.Time) {
	s.blockOnUsage(ctx, m, observation, now)
}

func (s *Server) ClearUsageBlocker(ctx context.Context, m model.Manifest, blocker model.Blocker, now time.Time) {
	s.clearUsageBlocker(ctx, m, blocker, now)
}

// AsItemAgent is ctx of a call made with itemID's agent's credential.
func AsItemAgent(ctx context.Context, itemID string) context.Context {
	return context.WithValue(ctx, identityKey{}, identity{principal: principal{kind: credential.Item, itemID: itemID}})
}

// Messages.

// LinkPrompts links history entries to the messages they were, as
// GetHistory does.
func (s *Server) LinkPrompts(itemID string, messages []*v1.ConversationMessage) {
	s.linkPrompts(itemID, messages)
}

// Notices.

// HoldTurnNotice holds a notice of sender's turn for receiver, as a notice
// for an agent seen busy is, and rechecks it as its holder does.
func (s *Server) HoldTurnNotice(ctx context.Context, receiver, sender string) error {
	if err := s.holdNotice(receiver, sender, "settled", "test-"+id()); err != nil {
		return err
	}
	s.recheckHeld(ctx, receiver)
	return nil
}

// TurnAsker is the item that asked for the turn itemID's agent ended at.
func (s *Server) TurnAsker(ctx context.Context, itemID string, at time.Time) string {
	return s.turnAsker(ctx, itemID, at)
}

// HeldNotices counts the notices held for receiver.
func (s *Server) HeldNotices(receiver string) int {
	held, _ := s.heldFor(receiver)
	return len(held)
}

// SetBeforeTitleSave runs hook as a title job is about to save its title.
func (s *Server) SetBeforeTitleSave(hook func(itemID string)) {
	if hook == nil {
		s.beforeTitleSave.Store(nil)
		return
	}
	s.beforeTitleSave.Store(&hook)
}

// UpdateItemUnlocked runs UpdateItem's handler without the item lock the
// API takes, as the daemon's own writers do.
func (s *Server) UpdateItemUnlocked(ctx context.Context, req *v1.UpdateItemRequest) error {
	_, err := s.UpdateItem(ctx, connect.NewRequest(req))
	return err
}
