package app

import (
	"context"

	"fmt"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
)

// CommitWorkItemWorkspace retains checkout changes before a later release.
// It shares the resource-operation lock with all other workspace mutations.
func (a *App) CommitWorkItemWorkspace(ctx context.Context, opts ResolveOptions, message string) (string, []string, error) {
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return "", nil, err
	}
	defer operation.Release()
	if m.Checkout.Claim == nil {
		return "", nil, fmt.Errorf("item has no workspace claim")
	}
	runtime, err := a.AgentRuntimeStatus(ctx, ResolveOptions{Selector: m.ID})
	if err != nil {
		return "", nil, err
	}
	if runtime.Online {
		return "", nil, fmt.Errorf("agent is still running")
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return "", nil, err
	}
	status, err := slot.Status(ctx)
	branch := status.Git.CurrentBranch
	if err == nil {
		err = status.Git.BranchError
	}
	if err != nil {
		return "", nil, err
	}
	if branch != m.Checkout.Specification.Branch {
		return "", nil, fmt.Errorf("checkout branch does not match its claim")
	}
	removed, err := a.removeAttachedCopies(ctx, m)
	if err != nil {
		return "", removed, err
	}
	status, err = slot.Status(ctx)
	if err == nil {
		err = status.Git.StatusError
	}
	if err != nil || !status.Git.Dirty {
		return "", removed, err
	}
	if message == "" {
		message = "wi: retain workspace changes"
	}
	commit, err := workspacecore.GitOperations(slot).CommitAll(ctx, message)
	if err != nil {
		return commit, removed, err
	}
	// A clone's commit reaches the store by export.
	exported, err := slot.Export(ctx)
	if err != nil {
		return commit, removed, fmt.Errorf("committed %s in the slot; export failed: %w", commit, err)
	}
	if exported.Behind {
		removed = append(removed, "the item's branch has commits the slot lacks; the commit stays in the slot until it is rebased onto origin/self")
		return commit, removed, nil
	}
	if workspacecore.IsClone(m) && exported.Head != "" {
		// The commit the store received, not the one the slot named.
		commit = exported.Head
	}
	return commit, removed, nil
}
