package app

import (
	"context"
	"errors"
	"fmt"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/apperr"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/repofiles"
	"github.com/regb/workitem/internal/workspacefiles"
)

var (
	// ErrNoWorkspaceClaim means the item has no checkout to read or edit.
	ErrNoWorkspaceClaim = errors.New("item has no workspace claim")
	// ErrWorkspaceClaimChanged means the checkout was released or reclaimed
	// since the caller read from it.
	ErrWorkspaceClaimChanged = apperr.Stalef("workspace claim changed since it was read; reload before continuing")
	// ErrCheckoutBranch means the checkout is not on the item's branch, so
	// Wi does not edit it.
	ErrCheckoutBranch = errors.New("checkout branch does not match its claim")
	// ErrNotActive refuses an edit to an item that is not active.
	ErrNotActive = errors.New("item is not active")
)

func (a *App) workspaceSlots() workspacecore.SlotProvider {
	if a.WorkspaceSlots != nil {
		return a.WorkspaceSlots
	}
	return workspacecore.NewSlots(a.Git, a.ResolveItem).WithSnapshotGit(gitpkg.New("git")).WithRepositoryFiles(repofiles.CopyInto).WithPlacementRegistry(a.PlacementRegistry).WithClone(a.cloneOptions())
}

func (a *App) SearchWorkspaceFiles(ctx context.Context, opts ResolveOptions, query string) ([]string, error) {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil {
		return nil, err
	}
	if m.Checkout.Claim == nil {
		return nil, ErrNoWorkspaceClaim
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return nil, err
	}
	return slot.Search(ctx, query)
}

// WorkspaceClaim is the fence a caller passes back to read or save a file.
type WorkspaceClaim struct {
	ID         string
	Generation uint32
}

// lockClaim takes the item's operation lock and checks that its current claim
// is the one the caller read from. The caller releases the lock.
func (a *App) lockClaim(ctx context.Context, opts ResolveOptions, expected WorkspaceClaim) (model.Manifest, func(), error) {
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return model.Manifest{}, nil, err
	}
	release := func() { _ = operation.Release() }
	claim := m.Checkout.Claim
	if claim == nil {
		release()
		return m, nil, ErrNoWorkspaceClaim
	}
	if claim.ID != expected.ID || claim.Generation != uint64(expected.Generation) {
		release()
		return m, nil, ErrWorkspaceClaimChanged
	}
	return m, release, nil
}

// WorkspaceFilePaths lists the checkout's tracked and non-ignored untracked
// paths with the claim they were listed from.
func (a *App) WorkspaceFilePaths(ctx context.Context, opts ResolveOptions) ([]string, bool, WorkspaceClaim, error) {
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return nil, false, WorkspaceClaim{}, err
	}
	defer operation.Release()
	claim := m.Checkout.Claim
	if claim == nil {
		return nil, false, WorkspaceClaim{}, ErrNoWorkspaceClaim
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return nil, false, WorkspaceClaim{}, err
	}
	paths, truncated, err := slot.List(ctx)
	if err != nil {
		return nil, false, WorkspaceClaim{}, err
	}
	return paths, truncated, WorkspaceClaim{ID: claim.ID, Generation: uint32(claim.Generation)}, nil
}

// WorkspaceFile reads one file of the expected claim.
func (a *App) WorkspaceFile(ctx context.Context, opts ResolveOptions, claim WorkspaceClaim, p string) (workspacefiles.File, error) {
	if err := workspacefiles.ValidPath(p); err != nil {
		return workspacefiles.File{}, err
	}
	m, release, err := a.lockClaim(ctx, opts, claim)
	if err != nil {
		return workspacefiles.File{}, err
	}
	defer release()
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return workspacefiles.File{}, err
	}
	return slot.Read(ctx, p)
}

// WorkspaceDocument reads one PDF of the expected claim.
func (a *App) WorkspaceDocument(ctx context.Context, opts ResolveOptions, claim WorkspaceClaim, p string) ([]byte, string, error) {
	if err := workspacefiles.ValidPath(p); err != nil {
		return nil, "", err
	}
	m, release, err := a.lockClaim(ctx, opts, claim)
	if err != nil {
		return nil, "", err
	}
	defer release()
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return nil, "", err
	}
	return slot.ReadDocument(ctx, p)
}

// SaveWorkspaceFile replaces an existing text file of an active item's
// expected claim, when its content still has the expected digest and the
// checkout is on the item's branch.
func (a *App) SaveWorkspaceFile(ctx context.Context, opts ResolveOptions, claim WorkspaceClaim, p, content, digest string) (workspacefiles.File, error) {
	if err := workspacefiles.ValidPath(p); err != nil {
		return workspacefiles.File{}, err
	}
	m, release, err := a.lockClaim(ctx, opts, claim)
	if err != nil {
		return workspacefiles.File{}, err
	}
	defer release()
	if m.State != model.StateActive {
		return workspacefiles.File{}, ErrNotActive
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return workspacefiles.File{}, err
	}
	status, err := slot.Status(ctx)
	branch := status.Git.CurrentBranch
	if err == nil {
		err = status.Git.BranchError
	}
	if err != nil {
		return workspacefiles.File{}, err
	}
	if expected := expectedCheckoutBranch(m); branch != expected {
		return workspacefiles.File{}, fmt.Errorf("%w: %w", ErrCheckoutBranch, workspacecore.BranchMismatch(expected, branch))
	}
	return slot.Save(ctx, p, content, digest)
}
