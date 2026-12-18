package app

import (
	"context"
	"fmt"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/model"
)

type WorkspaceStatusResult = workspacecore.StatusResult
type WorkspaceReleaseResult = workspacecore.ReleaseResult
type checkoutRelease = workspacecore.CheckoutRelease

// WorkspaceStatus inspects only the repository worktree.
func (a *App) WorkspaceStatus(ctx context.Context, opts ResolveOptions) (WorkspaceStatusResult, error) {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil {
		return WorkspaceStatusResult{}, err
	}
	if m.Checkout.Claim == nil {
		return a.workspaceService().Status(ctx, opts)
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return WorkspaceStatusResult{}, err
	}
	return slot.Status(ctx)
}

// EnsureWorkItemWorkspace materializes only the repository worktree.
func (a *App) EnsureWorkItemWorkspace(ctx context.Context, opts ResolveOptions) (CompositionResult, error) {
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return CompositionResult{}, err
	}
	defer operation.Release()
	opts.Selector = m.ID
	res, err := a.workspaceService().Ensure(ctx, opts)
	if err != nil {
		return CompositionResult{}, err
	}
	return CompositionResult{WorkItemID: res.WorkItemID, Checkout: res.Manifest.Checkout, Manifest: res.Manifest, Warnings: res.Warnings}, nil
}

func (a *App) ensureWorkspaceCheckout(ctx context.Context, opts ResolveOptions, m model.Manifest, create bool) (model.Manifest, []string, error) {
	return a.workspaceService().EnsureCheckout(ctx, opts, m, create)
}

// ReleaseWorkItemWorkspace releases the item's claim on a clean checkout.
// With destroy, uncommitted changes are committed to the item's branch
// first (exported from a clone), so a dirty checkout is no reason to
// refuse, and the slot is then destroyed instead of kept warm. A destroy
// that fails after the release is returned as a
// *workspacecore.SlotDestroyError with the saved result.
func (a *App) ReleaseWorkItemWorkspace(ctx context.Context, opts ResolveOptions, destroy bool) (WorkspaceReleaseResult, error) {
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return WorkspaceReleaseResult{}, err
	}
	defer operation.Release()
	opts.Selector = m.ID
	removed, err := a.removeAttachedCopies(ctx, m)
	if err != nil {
		return WorkspaceReleaseResult{Warnings: removed}, err
	}
	if destroy && m.Checkout.Claim != nil && !workspacecore.SlotDestroying(m) {
		runtime, err := a.Store.LoadAgentRuntime(m.ID)
		if err != nil {
			return WorkspaceReleaseResult{Warnings: removed}, err
		}
		if a.primaryAgentService().ObserveOwnership(runtime).ProcessAlive {
			return WorkspaceReleaseResult{Warnings: removed}, fmt.Errorf("agent runtime %s is still active; run `wi agent runtime stop --item %s`, wait for it to exit, then release the workspace", runtime.ID, m.ID)
		}
		kept, err := a.keepChangesBeforeDestroy(ctx, m, "release")
		removed = append(removed, kept...)
		if err != nil {
			return WorkspaceReleaseResult{Warnings: removed}, err
		}
	}
	result, err := a.workspaceService().Release(ctx, opts, destroy)
	result.Warnings = append(removed, result.Warnings...)
	return result, err
}

// keepChangesBeforeDestroy commits what the checkout has uncommitted to
// the item's branch (for a clone, in the slot, then exported), so that
// destroying the slot loses no work. The commit is kept whatever follows.
func (a *App) keepChangesBeforeDestroy(ctx context.Context, m model.Manifest, occasion string) ([]string, error) {
	commit, err := a.workspaceService().CommitChanges(ctx, m, fmt.Sprintf("wi: uncommitted changes at %s\n\nWi committed the checkout as it was before destroying its slot.", occasion))
	if err != nil {
		return nil, fmt.Errorf("keep uncommitted changes before destroying the slot: %w", err)
	}
	if commit == "" {
		return nil, nil
	}
	branch := expectedCheckoutBranch(m)
	_ = a.Store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, a.now(), "workspace.changes_committed", map[string]any{"commit": commit, "branch": branch}))
	return []string{fmt.Sprintf("committed uncommitted changes to %s as %.12s", branch, commit)}, nil
}

// ensureCheckoutReleasable removes unchanged copies of the item's
// attachments, then checks that nothing uncommitted is left. It returns what
// it removed.
func (a *App) ensureCheckoutReleasable(ctx context.Context, m model.Manifest) ([]string, error) {
	if workspacecore.SlotDestroying(m) {
		// An earlier release found the checkout releasable, then failed to
		// destroy its slot, which no longer runs commands. Releasing checks the
		// host worktree again; only the destroy remains.
		return nil, nil
	}
	removed, err := a.removeAttachedCopies(ctx, m)
	if err != nil {
		return removed, err
	}
	return removed, a.workspaceService().EnsureReleasable(ctx, m)
}

func (a *App) releaseCheckout(ctx context.Context, m model.Manifest, destroy bool) (checkoutRelease, error) {
	return a.workspaceService().ReleaseCheckout(ctx, m, destroy)
}

func expectedCheckoutBranch(m model.Manifest) string {
	return workspacecore.ExpectedBranch(m)
}
