package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/app/contract"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/regb/workitem/internal/agent"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/leftovers"
	itemlock "github.com/regb/workitem/internal/lock"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/store"
)

// The setup record lives in the store, where the daemon reads it too.
const (
	SetupRunning   = store.SetupRunning
	SetupSucceeded = store.SetupSucceeded
	SetupFailed    = store.SetupFailed
	SetupSkipped   = store.SetupSkipped
)

type SetupRun = store.SetupRun

type SetupResult struct {
	WorkItemID string   `json:"work_item_id"`
	Ran        bool     `json:"ran"`
	Run        SetupRun `json:"run"`
	Warnings   []string `json:"warnings"`
}

// SetupStatus is the setup of an item's current claim, with the end of its
// log, for clients that show progress.
type SetupStatus struct {
	WorkItemID string    `json:"work_item_id"`
	Current    bool      `json:"current"`
	Run        *SetupRun `json:"run,omitempty"`
	LogTail    string    `json:"log_tail,omitempty"`
}

type skipSetupKey struct{}

// WithSkipSetup starts agents under ctx without setting up a new claim
// first, recording the setup as skipped: the escape when setup itself is
// broken.
func WithSkipSetup(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipSetupKey{}, true)
}

func skipSetup(ctx context.Context) bool {
	skip, _ := ctx.Value(skipSetupKey{}).(bool)
	return skip
}

// SetupWorkspace makes the item's checkout ready for work: it claims a
// checkout if there is none, then runs the setup hooks (repository files,
// the setup command) unless this claim was already set up. The item lock is
// released while setup runs; a result for a claim that changed meanwhile is
// reported, never published as the new claim's. rerun repeats a finished
// setup, refused while an agent runs in the checkout.
func (a *App) SetupWorkspace(ctx context.Context, opts ResolveOptions, rerun bool) (SetupResult, error) {
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return SetupResult{}, err
	}
	if m.State == model.StateClosed {
		_ = operation.Release()
		return SetupResult{}, fmt.Errorf("work item %s is closed", m.ID)
	}
	// An agent already working in the checkout is never set up under.
	if existing, err := a.Store.LoadAgentRuntime(m.ID); err == nil && a.primaryAgentService().ObserveOwnership(existing).ProcessAlive {
		_ = operation.Release()
		if rerun {
			return SetupResult{}, fmt.Errorf("an agent runs in %s's checkout; stop it before setting the checkout up again", m.ID)
		}
		return SetupResult{WorkItemID: m.ID, Warnings: []string{}}, nil
	}
	m, warnings, err := a.ensureWorkspaceCheckout(ctx, ResolveOptions{Selector: m.ID, CWD: opts.CWD, Env: opts.Env}, m, true)
	_ = operation.Release()
	if err != nil {
		return SetupResult{}, err
	}
	result, err := a.setupClaim(ctx, m, rerun)
	result.Warnings = append(warnings, result.Warnings...)
	return result, err
}

// claimSlotName names a claim's slot for people: its worktree slot, or its
// driver's slot.
func claimSlotName(c model.WorkspaceClaim) string {
	if c.Placement != nil && c.Placement.Driver != "host" && c.Placement.SlotID != "" {
		return c.Placement.SlotID
	}
	return c.Slot
}

// ensureWorkspaceSetup keeps an agent from starting on a claim whose setup
// has not succeeded, running it now if needed.
func (a *App) ensureWorkspaceSetup(ctx context.Context, m model.Manifest) ([]string, error) {
	result, err := a.setupClaim(ctx, m, false)
	return result.Warnings, err
}

// setupClaim sets the claim up under the item's setup lock.
func (a *App) setupClaim(ctx context.Context, m model.Manifest, rerun bool) (SetupResult, error) {
	result := SetupResult{WorkItemID: m.ID, Warnings: []string{}}
	claim := m.Checkout.Claim
	if !m.Checkout.Present() || claim == nil {
		return result, fmt.Errorf("work item %s has no checkout to set up", m.ID)
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return result, err
	}
	if a.setupDir() == "" {
		return result, nil
	}
	lock, err := itemlock.Acquire(ctx, a.setupPath(m.ID, ".lock"))
	if err != nil {
		return result, err
	}
	defer lock.Release()
	previous, _ := a.readSetupRun(m.ID)
	if previous.Ready(claim.ID) && !rerun {
		result.Run = previous
		return result, nil
	}
	now := a.Clock.Now().UTC()
	run := SetupRun{ClaimID: claim.ID, Generation: claim.Generation, StartedAt: now, Log: a.setupPath(m.ID, "-"+strconv.FormatUint(claim.Generation, 10)+".log")}
	if skipSetup(ctx) {
		run.Status, run.FinishedAt, run.Log = SetupSkipped, &now, ""
		result.Run = run
		result.Warnings = append(result.Warnings, "workspace setup skipped for this checkout")
		return result, a.writeSetupRun(m.ID, run)
	}
	run.Status = SetupRunning
	if err := a.writeSetupRun(m.ID, run); err != nil {
		return result, err
	}
	log, err := os.OpenFile(run.Log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return result, fmt.Errorf("open setup log: %w", err)
	}
	defer log.Close()
	fmt.Fprintf(log, "== setup of %s in %s at %s\n", m.ID, slot.Path(), now.Format(time.RFC3339))
	if claim.Reuse != nil {
		summary := claim.Reuse.Summary(claimSlotName(*claim))
		if summary == "" {
			summary = "reused slot " + claimSlotName(*claim) + ": its checkout held nothing untracked to remove"
		}
		fmt.Fprintf(log, "== %s\n", summary)
	}
	warnings, setupErr := a.runSetupHooks(ctx, m, *claim, io.Writer(log))
	finished := a.Clock.Now().UTC()
	run.FinishedAt, run.Warnings, run.Status = &finished, warnings, SetupSucceeded
	if setupErr != nil {
		run.Status, run.Error = SetupFailed, setupErr.Error()
		fmt.Fprintf(log, "== failed: %s\n", setupErr)
	} else {
		fmt.Fprintf(log, "== done in %s\n", finished.Sub(now).Round(time.Millisecond))
	}
	result.Ran, result.Run = true, run
	result.Warnings = append(result.Warnings, warnings...)
	if err := a.writeSetupRun(m.ID, run); err != nil {
		return result, err
	}
	event := map[string]any{"claim_id": claim.ID, "claim_generation": claim.Generation, "status": run.Status, "duration_ms": finished.Sub(now).Milliseconds()}
	if err := a.Store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, finished, "workspace.setup_finished", event)); err != nil {
		result.Warnings = append(result.Warnings, "could not record workspace.setup_finished: "+err.Error())
	}
	if setupErr != nil {
		return result, fmt.Errorf("workspace setup failed: %w (log: %s); the checkout stays claimed, so retry with `wi workspace setup %s`", setupErr, run.Log, m.ID)
	}
	if current, err := a.Store.LoadManifest(m.ID); err == nil && (current.Checkout.Claim == nil || current.Checkout.Claim.ID != claim.ID) {
		return result, fmt.Errorf("the checkout of %s changed while it was being set up; the result applies to the earlier checkout only", m.ID)
	}
	_ = slot.MarkSetup(ctx)
	return result, nil
}

func (a *App) runSetupHooks(ctx context.Context, m model.Manifest, claim model.WorkspaceClaim, log io.Writer) ([]string, error) {
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return nil, err
	}
	// Environment plugins (direnv) evaluate the checkout's files on the host.
	subject := plugin.Subject{ItemID: m.ID, RepositoryID: m.Repository.ID, CheckoutPath: slot.HostPath(), BoundaryPath: slot.HostPath(), ClaimID: claim.ID, Generation: claim.Generation, Mode: string(agent.ModeHeadless)}
	env, _, warnings, err := a.baseRuntimeEnvironment(ctx, agent.ModeHeadless, subject)
	if err != nil {
		return warnings, err
	}
	// Setup commands get what the agent gets: the item's variables, its
	// placement's, its repository's and its environment's, secrets included.
	vars, err := a.resolveItemVariables(ctx, m)
	if err != nil {
		return warnings, err
	}
	maps.Copy(env, vars.Values)
	values, err := a.secretValues(vars)
	if err != nil {
		return warnings, err
	}
	maps.Copy(env, values)
	reused := claim.Reuse != nil
	if previous, err := slot.SetupClaim(ctx); err == nil && previous != claim.ID {
		reused = true
	}
	root := m.Repository.OperationalRoot()
	env["WI_ID"], env["WI_WORKTREE"], env["WI_REPOSITORY_ID"] = m.ID, slot.Path(), m.Repository.ID
	env[leftovers.Variable] = claim.ID
	env["WI_SLOT"], env["WI_SLOT_REUSED"] = filepath.Base(slot.Path()), map[bool]string{true: "1", false: "0"}[reused]
	// The item's variables cross into an enclosing slot; the rest of the
	// daemon's environment does not.
	explicit := vars.Names()
	exec := func(ctx context.Context, req contract.ExecRequest) (int, error) {
		req.Explicit = append(req.Explicit, explicit...)
		return slot.Exec(ctx, req)
	}
	request := plugin.SetupRequest{
		Subject: subject, Slot: filepath.Base(slot.Path()), Reused: reused,
		RepositoryRoot: root, DefaultBranch: defaultBranch(ctx, m.Repository),
		FilesDir: a.Store.RepositoryFilesDir(m.Repository.ID), Environment: env, Log: log,
		Exec: exec, Put: slot.Put,
	}
	hookWarnings, err := a.Preparation.SetupCheckout(ctx, request)
	for _, warning := range hookWarnings {
		fmt.Fprintf(log, "warning: %s\n", warning)
	}
	warnings = append(warnings, hookWarnings...)
	if err != nil {
		return warnings, err
	}
	// Loading the checkout's environment now shows what is wrong with it
	// before an agent starts, and fills its caches.
	if _, err := a.slotCheckoutEnvironment(ctx, m, slot); err != nil {
		if ctx.Err() != nil {
			return warnings, ctx.Err()
		}
		warning := checkoutEnvironmentWarning(err)
		fmt.Fprintf(log, "warning: %s\n", warning)
		warnings = append(warnings, warning)
	}
	return warnings, nil
}

// defaultBranch is the repository's integration branch, or its store's HEAD.
func defaultBranch(ctx context.Context, repository model.Repository) string {
	if branch := strings.TrimSpace(repository.IntegrationBranch); branch != "" {
		return branch
	}
	root := repository.OperationalRoot()
	if root == "" {
		return ""
	}
	command := exec.CommandContext(ctx, "git", "--git-dir", root, "symbolic-ref", "--short", "HEAD")
	command.Env = gitpkg.RepositoryEnvironment()
	output, err := command.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

// WorkspaceSetupStatus reports the setup of the item's current claim.
func (a *App) WorkspaceSetupStatus(ctx context.Context, opts ResolveOptions) (SetupStatus, error) {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil {
		return SetupStatus{}, err
	}
	return a.setupStatus(m), nil
}

func (a *App) setupStatus(m model.Manifest) SetupStatus {
	status := SetupStatus{WorkItemID: m.ID}
	run, err := a.readSetupRun(m.ID)
	if err != nil || run.ClaimID == "" {
		return status
	}
	status.Run = &run
	status.Current = m.Checkout.Claim != nil && m.Checkout.Claim.ID == run.ClaimID
	if run.Log != "" {
		status.LogTail = tailFile(run.Log, 4<<10)
	}
	return status
}

func (a *App) setupRuns() store.SetupRuns {
	if a.AgentRuntimeStateRoot == "" {
		return store.SetupRuns{}
	}
	return store.SetupRuns{Dir: filepath.Join(a.AgentRuntimeStateRoot, "setup")}
}

func (a *App) setupDir() string { return a.setupRuns().Dir }

func (a *App) setupPath(id, suffix string) string { return a.setupRuns().Path(id, suffix) }

func (a *App) readSetupRun(id string) (SetupRun, error) { return a.setupRuns().Read(id) }

func (a *App) writeSetupRun(id string, run SetupRun) error { return a.setupRuns().Write(id, run) }

// tailFile returns about the last limit bytes of a file, from a line start.
func tailFile(path string, limit int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	start := max(info.Size()-limit, 0)
	buffer := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(buffer, start); err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	text := string(buffer)
	if start > 0 {
		if index := strings.IndexByte(text, '\n'); index >= 0 {
			text = text[index+1:]
		}
	}
	return text
}
