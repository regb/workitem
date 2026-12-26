package app

import (
	"context"
	"fmt"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
)

// MoveOptions name the placement profile an item moves to. Force aborts a
// busy agent's turn, and leaves a clone slot that cannot be reached.
type MoveOptions struct {
	Placement string
	Force     bool
}

// MoveResult reports a move.
type MoveResult struct {
	Manifest model.Manifest
	Warnings []string
}

// Move takes an item off its placement: it stops the agent, sets the
// checkout's uncommitted changes aside, releases the slot, and selects the
// new placement, whose checkout gets the changes back when it is claimed.
func (a *App) Move(ctx context.Context, opts ResolveOptions, move MoveOptions) (MoveResult, error) {
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return MoveResult{}, err
	}
	defer operation.Release()
	from := m.PlacementProfileName()
	if m.State == model.StateClosed {
		return MoveResult{Manifest: m}, apperr.Preconditionf("work item %s is closed", m.ID)
	}
	if from == move.Placement {
		return MoveResult{Manifest: m}, apperr.Preconditionf("work item %s is already on placement %s", m.ID, from)
	}
	result := MoveResult{Manifest: m}
	if m.Checkout.Claim != nil {
		if err := a.leaveSlot(ctx, &m, opts, move.Force, &result.Warnings); err != nil {
			return result, err
		}
	}
	now := a.now()
	m.Checkout.Specification.Executor = move.Placement
	m.UpdatedAt = now
	if err := a.Store.SaveManifest(ctx, m); err != nil {
		return result, err
	}
	result.Manifest = m
	_ = a.Store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, now, "work_item.moved", map[string]any{"from": from, "to": move.Placement, "forced": move.Force}))
	return result, nil
}

func (a *App) leaveSlot(ctx context.Context, m *model.Manifest, opts ResolveOptions, force bool, warnings *[]string) error {
	stopped, err := a.stopRuntimeForArchive(ctx, *m, opts, force)
	*warnings = append(*warnings, stopped...)
	if err != nil {
		return err
	}
	workspaces := a.workspaceService()
	// A slot whose claim never got its checkout, as after a move to a
	// placement that does not work, holds nothing to keep.
	unseeded, err := workspaces.Unseeded(ctx, *m)
	if err != nil {
		return err
	}
	if !unseeded {
		aside, more, err := workspaces.SetAside(ctx, *m, force)
		*m, *warnings = aside, append(*warnings, more...)
		if err != nil {
			return err
		}
	}
	released, more, _, err := a.closeWorkspace(ctx, *m, force || unseeded, unseeded, opts.Env)
	*warnings = append(*warnings, more...)
	if err == nil && released.Checkout.Claim != nil {
		err = fmt.Errorf("the item's checkout is still in use")
	}
	if err != nil {
		// The item stays: so do its changes.
		_, more, restoreErr := workspaces.RestoreMoved(ctx, *m)
		*warnings = append(*warnings, more...)
		if restoreErr != nil {
			*warnings = append(*warnings, "its uncommitted changes are restored when it next starts: "+restoreErr.Error())
		}
		return err
	}
	*m = released
	return nil
}
