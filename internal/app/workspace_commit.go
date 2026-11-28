package app

import (
	"context"
	"fmt"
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
	slot, err := a.workspaceSlots().Slot(ctx, *m.Checkout.Claim)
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
	commit, err := slot.CommitAll(ctx, message)
	return commit, removed, err
}
