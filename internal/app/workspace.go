package app

import (
	"context"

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

func (a *App) ReleaseWorkItemWorkspace(ctx context.Context, opts ResolveOptions) (WorkspaceReleaseResult, error) {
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
	result, err := a.workspaceService().Release(ctx, opts)
	result.Warnings = append(removed, result.Warnings...)
	return result, err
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

func (a *App) releaseCheckout(ctx context.Context, m model.Manifest) (checkoutRelease, error) {
	return a.workspaceService().ReleaseCheckout(ctx, m)
}

func expectedCheckoutBranch(m model.Manifest) string {
	return workspacecore.ExpectedBranch(m)
}
