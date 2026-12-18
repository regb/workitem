package app

import (
	"context"
	"errors"
	"fmt"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"strings"
	"time"

	"github.com/regb/workitem/internal/model"
)

// ShelveOptions say how an item is shelved. Force aborts a busy agent's
// turn. Destroy commits the checkout's uncommitted changes to the item's
// branch, then destroys its slot instead of keeping it warm.
type ShelveOptions struct {
	Force   bool
	Destroy bool
}

func (a *App) Shelve(ctx context.Context, opts ResolveOptions, force bool) (StateTransitionResult, error) {
	return a.ShelveWith(ctx, opts, ShelveOptions{Force: force})
}

// ShelveWith shelves an active item: its agent stopped, its claim released.
func (a *App) ShelveWith(ctx context.Context, opts ResolveOptions, shelve ShelveOptions) (StateTransitionResult, error) {
	force := shelve.Force
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return StateTransitionResult{}, err
	}
	defer operation.Release()
	if m.State == model.StateClosed {
		return StateTransitionResult{}, fmt.Errorf("work item %s is closed; run `wi state set backlog --item %s` before shelving it", m.ID, m.ID)
	}
	prevState := m.State
	if prevState == model.StateBacklog {
		cap := a.DeepWorkCapacity()
		return StateTransitionResult{WorkItemID: m.ID, PreviousState: prevState, State: m.State, Changed: false, Manifest: m, DeepWork: m.DeepWork, Capacity: &cap}, nil
	}
	if prevState != model.StateActive {
		return StateTransitionResult{}, fmt.Errorf("invalid state transition %s -> %s", prevState, model.StateBacklog)
	}
	// Like close, shelving stops an idle agent first; a busy one refuses
	// unless forced. Check the checkout before touching the runtime.
	var stopWarnings []string
	if shelve.Destroy {
		stopWarnings, err = a.commitChangesForClose(ctx, m, opts, force, "shelve")
	} else {
		stopWarnings, err = a.prepareArchive(ctx, m, opts, force)
	}
	if err != nil {
		return StateTransitionResult{WorkItemID: m.ID, PreviousState: prevState, State: m.State, Manifest: m, Warnings: stopWarnings}, err
	}
	m, workspaceWarnings, workspaceChanged, err := a.closeWorkspace(ctx, m, force, shelve.Destroy, opts.Env)
	workspaceWarnings = append(stopWarnings, workspaceWarnings...)
	if err != nil {
		return StateTransitionResult{}, err
	}
	now := a.now()
	m.State = model.StateBacklog
	m.StateChangedAt = now
	m.UpdatedAt = now
	if err := a.Store.SaveManifest(ctx, m); err != nil {
		return StateTransitionResult{}, err
	}
	data := map[string]any{"previous_state": prevState, "new_state": m.State, "workspace_closed": workspaceChanged, "forced": force}
	_ = a.Store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, now, "work_item.shelved", data))
	cap := a.DeepWorkCapacity()
	return StateTransitionResult{WorkItemID: m.ID, PreviousState: prevState, State: m.State, Changed: true, Manifest: m, DeepWork: m.DeepWork, Capacity: &cap, Warnings: workspaceWarnings}, nil
}

// CloseOptions says how an item ends. Force aborts a busy agent's turn.
// CommitChanges commits the checkout's uncommitted changes to the item's
// branch instead of refusing to close; reopening the item finds them there.
// Destroy does the same, then destroys the slot instead of keeping it warm.
type CloseOptions struct {
	Resolution    string
	Force         bool
	CommitChanges bool
	Destroy       bool
}

// Close stops the runtime, releases the workspace, and records the item as
// closed with a resolution. Whether the work was completed is independent of
// the item being closed.
func (a *App) Close(ctx context.Context, opts ResolveOptions, close CloseOptions) (StateTransitionResult, error) {
	resolution, force := close.Resolution, close.Force
	if resolution == "" {
		resolution = model.ResolutionCompleted
	}
	if !model.ValidResolution(resolution) {
		return StateTransitionResult{}, fmt.Errorf("invalid resolution %q; expected completed, abandoned, or superseded", resolution)
	}
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return StateTransitionResult{}, err
	}
	defer operation.Release()
	prevState := m.State
	if m.State == model.StateClosed {
		return StateTransitionResult{WorkItemID: m.ID, PreviousState: prevState, State: m.State, Changed: false, Manifest: m}, nil
	}
	var warnings []string
	if close.CommitChanges || close.Destroy {
		warnings, err = a.commitChangesForClose(ctx, m, opts, force, "close")
	} else {
		warnings, err = a.prepareArchive(ctx, m, opts, force)
	}
	if err != nil {
		return StateTransitionResult{WorkItemID: m.ID, PreviousState: prevState, State: m.State, Manifest: m, Warnings: warnings}, err
	}
	return a.finishArchive(ctx, m, prevState, resolution, opts.Env, force, close.Destroy, warnings)
}

// forcedClone reports a forced close or shelve of a clone claim, which may
// go on without reaching the slot; see closeWorkspace.
func forcedClone(m model.Manifest, force bool) bool {
	return force && workspacecore.IsClone(m) && !workspacecore.SlotDestroying(m)
}

func (a *App) prepareArchive(ctx context.Context, m model.Manifest, opts ResolveOptions, force bool) ([]string, error) {
	// Validate worktree safety before changing any live runtime state. A
	// forced close of a clone whose slot fails its checks goes on; the
	// workspace close reports it.
	removed, err := a.ensureCheckoutReleasable(ctx, m)
	if err != nil && !forcedClone(m, force) {
		return removed, err
	}
	warnings, err := a.stopRuntimeForArchive(ctx, m, opts, force)
	return append(removed, warnings...), err
}

// commitChangesForClose stops the agent first, so nothing writes behind the
// commit, then commits what the checkout still has uncommitted. A commit is
// kept even if closing later fails.
func (a *App) commitChangesForClose(ctx context.Context, m model.Manifest, opts ResolveOptions, force bool, occasion string) ([]string, error) {
	warnings, err := a.stopRuntimeForArchive(ctx, m, opts, force)
	if err != nil {
		return warnings, err
	}
	// An earlier release kept the work and began destroying the slot, which
	// no longer runs commands: only the destroy remains.
	if workspacecore.SlotDestroying(m) {
		return warnings, nil
	}
	// Unchanged copies of attachments are kept by the item, not the branch.
	removed, err := a.removeAttachedCopies(ctx, m)
	warnings = append(warnings, removed...)
	if err != nil {
		if !forcedClone(m, force) {
			return warnings, err
		}
		return append(warnings, "forced close could not reach the clone slot to commit: "+err.Error()), nil
	}
	commit, err := a.workspaceService().CommitChanges(ctx, m, fmt.Sprintf("wi: uncommitted changes at %s\n\nWi committed the checkout as it was when the item was %s.", occasion, pastTense(occasion)))
	if err != nil {
		if !forcedClone(m, force) {
			return warnings, err
		}
		warnings = append(warnings, "forced close could not commit in the clone slot: "+err.Error())
		return warnings, nil
	}
	if commit != "" {
		branch := expectedCheckoutBranch(m)
		_ = a.Store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, a.now(), "workspace.changes_committed", map[string]any{"commit": commit, "branch": branch}))
		warnings = append(warnings, fmt.Sprintf("committed uncommitted changes to %s as %.12s", branch, commit))
	}
	removed, err = a.ensureCheckoutReleasable(ctx, m)
	if err != nil && forcedClone(m, force) {
		err = nil // the workspace close reports it
	}
	return append(warnings, removed...), err
}

// pastTense names what happened to the item at a commit's occasion.
func pastTense(occasion string) string {
	switch occasion {
	case "close":
		return "closed"
	case "shelve":
		return "shelved"
	}
	return occasion + "d"
}

func (a *App) finishArchive(ctx context.Context, m model.Manifest, prevState, resolution string, env map[string]string, force, destroy bool, warnings []string) (StateTransitionResult, error) {
	previousClaim := m.Checkout.Claim
	m, workspaceWarnings, workspaceChanged, err := a.closeWorkspace(ctx, m, force, destroy, env)
	if err != nil {
		return StateTransitionResult{WorkItemID: m.ID, PreviousState: prevState, State: m.State, Manifest: m, Warnings: append(warnings, workspaceWarnings...)}, fmt.Errorf("close not committed; external resources may already have changed: %w", err)
	}
	retained := m
	now := a.now()
	previousSlug := m.Slug
	// Commit workspace release separately from the typed lifecycle transition.
	// The typed close command accepts lifecycle, resolution, slug, and blocker
	// changes, not checkout edits. Retain a successful release if closing fails.
	var saveErr error
	if previousClaim != nil && m.Checkout.Claim == nil {
		m.UpdatedAt = now
		saveErr = a.Store.SaveManifest(ctx, m)
		if saveErr == nil {
			_ = a.Store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, now, "workspace.released", map[string]any{"claim_id": previousClaim.ID, "claim_generation": previousClaim.Generation, "executor": previousClaim.Executor, "state": m.State}))
		}
	}
	m.State = model.StateClosed
	m.Slug = ""
	m.Resolution = resolution
	m.Blockers = nil
	m.StateChangedAt = now
	m.UpdatedAt = now
	if saveErr == nil {
		saveErr = a.Store.SaveManifest(ctx, m)
	}
	if saveErr != nil {
		warnings = append(warnings, workspaceWarnings...)
		// Saving can fail before commit or after a lost acknowledgement. Report
		// canonical state, not the locally released claim or assumed lifecycle.
		if current, inspectErr := a.Store.LoadManifest(m.ID); inspectErr == nil {
			retained = current
		} else {
			warnings = append(warnings, "could not refresh retained close state: "+inspectErr.Error())
		}
		return StateTransitionResult{WorkItemID: m.ID, PreviousState: prevState, State: retained.State, Changed: retained.State != prevState, Manifest: retained, Warnings: warnings}, fmt.Errorf("workspace cleanup completed, but closed state could not be saved: %w", saveErr)
	}
	_ = a.Store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, now, "work_item.closed", map[string]any{"previous_state": prevState, "new_state": m.State, "resolution": resolution, "previous_slug": previousSlug, "workspace_closed": workspaceChanged, "forced": force}))
	warnings = append(warnings, workspaceWarnings...)
	return StateTransitionResult{WorkItemID: m.ID, PreviousState: prevState, State: m.State, Changed: true, Manifest: m, Warnings: warnings}, nil
}

func (a *App) stopRuntimeForArchive(ctx context.Context, m model.Manifest, opts ResolveOptions, force bool) ([]string, error) {
	runtime, err := a.Store.LoadAgentRuntime(m.ID)
	if err != nil {
		return nil, err
	}
	if !a.primaryAgentService().ObserveOwnership(runtime).ProcessAlive {
		return nil, nil
	}
	stopped, err := a.primaryAgentService().Stop(ctx, ResolveOptions{Selector: m.ID, CWD: opts.CWD, Env: opts.Env}, force)
	warnings := append([]string{}, stopped.Warnings...)
	if err != nil {
		return warnings, fmt.Errorf("stop agent runtime: %w", err)
	}
	if stopped.Changed {
		warnings = append(warnings, "requested agent runtime shutdown")
	}
	timeout := a.ArchiveRuntimeStopTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	deadline := time.Now().Add(timeout)
	terminated := false
	for a.primaryAgentService().ObserveOwnership(runtime).ProcessAlive {
		if err := ctx.Err(); err != nil {
			return warnings, err
		}
		if !time.Now().Before(deadline) {
			// A forced stop does not wait on a runtime that accepted its
			// shutdown and hangs: it ends the verified process group once.
			if force && !terminated {
				terminated = true
				ended, err := a.primaryAgentService().TerminateVerified(ctx, m.ID, runtime, "agent runtime did not exit after shutdown; terminated verified agent runtime process group")
				warnings = append(warnings, ended.Warnings...)
				if err != nil {
					return warnings, fmt.Errorf("stop agent runtime: %w", err)
				}
				deadline = time.Now().Add(timeout)
				continue
			}
			return warnings, fmt.Errorf("agent runtime %s did not exit within %s; the item was not changed", runtime.ID, timeout)
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return warnings, ctx.Err()
		case <-timer.C:
		}
	}
	return warnings, nil
}

// closeWorkspace closes the item's terminal and releases its claim. With
// destroy (or for an item that asked for a fresh slot) the slot is
// destroyed rather than kept warm; a destroy that fails once the claim is
// released and its work kept is reported as a warning, the release stands.
func (a *App) closeWorkspace(ctx context.Context, m model.Manifest, force, destroy bool, env map[string]string) (model.Manifest, []string, bool, error) {
	warnings := []string{}
	changed := false
	tmuxSession := strings.TrimSpace(m.TerminalSessionName())
	runtime, err := a.Store.LoadAgentRuntime(m.ID)
	if err != nil {
		return m, warnings, changed, err
	}
	if a.primaryAgentService().ObserveOwnership(runtime).ProcessAlive {
		return m, warnings, changed, fmt.Errorf("agent runtime %s is still active; run `wi agent runtime stop --item %s`, wait for it to exit, then retry", runtime.ID, m.ID)
	}
	terminal, err := a.Store.LoadTerminalRuntime(m.ID)
	if err != nil {
		return m, warnings, changed, err
	}
	if terminal == nil && (runtime == nil || runtime.Mode != "tui") {
		tmuxSession = ""
	}
	removed, err := a.ensureCheckoutReleasable(ctx, m)
	warnings = append(warnings, removed...)
	// A clone slot is checked by running commands in it. When it cannot be
	// reached, a forced close releases the claim without it and keeps the
	// claim's refs, so its last export stays reachable.
	abandonClone := false
	if err != nil {
		if !forcedClone(m, force) {
			return m, warnings, changed, err
		}
		abandonClone = true
		warnings = append(warnings, "forced close could not check the clone slot: "+err.Error())
	}

	canReleaseCheckout := true
	if a.Tmux != nil && tmuxSession != "" {
		if inTmux(env) {
			current, err := a.Tmux.CurrentSession(ctx)
			if err != nil {
				if !force {
					return m, warnings, changed, fmt.Errorf("could not determine current tmux session before closing workspace: %w", err)
				}
				warnings = append(warnings, "could not determine current tmux session; left tmux session and checkout running")
				canReleaseCheckout = false
			} else if current == tmuxSession {
				if !force {
					return m, warnings, changed, fmt.Errorf("cannot close current tmux session %s; run this command from outside it or pass --force to leave the workspace open", tmuxSession)
				}
				warnings = append(warnings, "left current terminal and checkout running; exit it, run `wi terminal close`, then `wi workspace release` when clean")
				canReleaseCheckout = false
			}
		}
		if canReleaseCheckout {
			exists, err := a.Tmux.HasSession(ctx, tmuxSession)
			if err != nil {
				if !force {
					return m, warnings, changed, fmt.Errorf("could not inspect tmux session before closing workspace: %w", err)
				}
				warnings = append(warnings, "could not inspect tmux session; left tmux session and checkout running: "+err.Error())
				canReleaseCheckout = false
			} else if exists {
				if err := a.Tmux.KillSession(ctx, tmuxSession); err != nil {
					if !force {
						return m, warnings, changed, fmt.Errorf("could not close tmux session before releasing checkout: %w", err)
					}
					warnings = append(warnings, "could not close tmux session; left checkout assigned: "+err.Error())
					canReleaseCheckout = false
				} else {
					changed = true
					warnings = append(warnings, "closed terminal session "+tmuxSession)
					_ = a.Store.AppendEvent(ctx, m.ID, model.NewEvent(a.now(), "terminal.closed", "wi", map[string]any{"session": tmuxSession, "reason": "lifecycle_cleanup"}))
					if err := a.Store.RemoveTerminalRuntime(ctx, m.ID); err != nil {
						warnings = append(warnings, "could not remove terminal-runtime handle cache: "+err.Error())
					}
				}
			}
		}
	}
	if !canReleaseCheckout {
		return m, warnings, changed, nil
	}

	hadCheckout := m.Checkout.Present() && m.Checkout.Claim != nil
	var released checkoutRelease
	err = nil
	if !abandonClone {
		released, err = a.releaseCheckout(ctx, m, destroy)
	}
	var destroyFailure *workspacecore.SlotDestroyError
	if errors.As(err, &destroyFailure) {
		warnings = append(warnings, err.Error())
		err = nil
	}
	var driverFailure *workspacecore.PlacementReleaseError
	if abandonClone || err != nil && forcedClone(m, force) && !errors.As(err, &driverFailure) {
		if err != nil {
			warnings = append(warnings, "forced close could not release the clone slot: "+err.Error())
		}
		abandoned, abandonErr := a.workspaceService().AbandonClone(ctx, m, destroy)
		if abandonErr != nil {
			return m, warnings, changed, abandonErr
		}
		return abandoned.Manifest, append(warnings, abandoned.Warnings...), true, nil
	}
	if err != nil {
		if !force || !errors.As(err, &driverFailure) {
			return m, warnings, changed, err
		}
		m.Checkout.ClearClaim()
		warnings = append(warnings, "forced close released the placement claim; the unreachable slot remains for collection: "+err.Error())
		return m, warnings, true, nil
	}
	m = released.Manifest
	warnings = append(warnings, released.Warnings...)
	if hadCheckout {
		changed = true
	}
	if err := a.Store.RemoveTerminalRuntime(ctx, m.ID); err != nil {
		warnings = append(warnings, "could not remove terminal-runtime handle cache: "+err.Error())
	}
	return m, warnings, changed, nil
}
