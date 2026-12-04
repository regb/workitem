package app

import (
	"context"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
)

// checkoutPath is the checkout as processes in the slot see it: the agent's
// working directory and WI_WORKTREE, and the directory its conversation is
// recorded under. It reads identity from the slot without inspecting files.
// An absent claim is normal for backlog items and terminal-only access.
func (a *App) checkoutPath(m model.Manifest) string {
	if m.Checkout.Claim == nil {
		return ""
	}
	slot, err := a.workspaceSlots().Slot(context.Background(), m)
	if err != nil {
		return ""
	}
	return slot.Path()
}

// checkoutHostPath is the checkout on the daemon's host, for host consumers:
// tmux windows and panes, the wi processes that supervise an agent, and
// plugins that read checkout files on the host (direnv). It is empty for a
// slot with no host-visible checkout.
func (a *App) checkoutHostPath(m model.Manifest) string {
	if m.Checkout.Claim == nil {
		return ""
	}
	slot, err := a.workspaceSlots().Slot(context.Background(), m)
	if err != nil {
		return ""
	}
	return slot.HostPath()
}

func (a *App) checkoutSnapshot(ctx context.Context, m model.Manifest) (contract.WorktreeSnapshot, error) {
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return contract.WorktreeSnapshot{}, err
	}
	result := contract.WorktreeSnapshot{Path: slot.Path(), Warnings: []string{}}
	if a.Git == nil {
		result.Unavailable = "git adapter is not configured"
		return result, nil
	}
	if err := slot.Ensure(ctx); err != nil {
		result.Unavailable = "checkout path is unavailable: " + err.Error()
		return result, nil
	}
	result.Head, result.Branch, result.Porcelain, err = slot.Snapshot(ctx)
	if err != nil {
		result.InspectionProblem = true
		result.Warnings = append(result.Warnings, "could not inspect checkout: "+err.Error())
	}
	return result, nil
}
