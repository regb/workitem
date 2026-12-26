package daemonapi

import (
	"connectrpc.com/connect"
	"context"
	"fmt"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/model"
)

func (s *Server) ShelveItem(ctx context.Context, req *connect.Request[v1.ShelveItemRequest]) (*connect.Response[v1.ShelveItemResponse], error) {
	c, err := s.canonical(ctx, req.Msg.ItemId, req.Msg.ExpectedRevision)
	if err != nil {
		return nil, rpcError(err)
	}
	value := item(c.Manifest, c.Revision)
	if value.State == v1.ItemState_ITEM_STATE_BACKLOG {
		return s.shelveItem(ctx, req)
	}
	if err := s.confirmTerminal(ctx, value.Id, req.Msg.ConfirmAttachedTerminal); err != nil {
		return nil, rpcError(err)
	}
	runtime, err := s.App.AgentRuntimeStatus(ctx, resolve(value.Id))
	if err != nil {
		return nil, rpcError(err)
	}
	if runtime.Online && s.App.AgentBusy(ctx, value.Id) {
		return nil, precondition("agent is busy")
	}
	job := s.startJob(ctx, "shelve_item", value.Id, value.Repository.Id, func(ctx context.Context, j *jobRun) error {
		unlock := s.lock(value.Id)
		defer unlock()
		j.phase("shelving item")
		result, err := s.shelveItem(ctx, req)
		if err == nil {
			j.change(func(v *v1.Job) { v.Warnings = result.Msg.Warnings })
		}
		return err
	})
	return response(&v1.ShelveItemResponse{Item: value, Job: job}, nil)
}

// MoveItem moves an item to another placement profile.
func (s *Server) MoveItem(ctx context.Context, req *connect.Request[v1.MoveItemRequest]) (*connect.Response[v1.MoveItemResponse], error) {
	c, err := s.canonical(ctx, req.Msg.ItemId, req.Msg.ExpectedRevision)
	if err != nil {
		return nil, rpcError(err)
	}
	id, from := c.Manifest.ID, c.Manifest.PlacementProfileName()
	if c.Manifest.State == model.StateClosed {
		return nil, precondition("closed item must be reopened first")
	}
	if req.Msg.PlacementProfile == "" {
		return nil, invalid("placement_profile is required")
	}
	profile, err := s.resolvePlacementProfile(ctx, req.Msg.PlacementProfile, c.Manifest.Repository.ID)
	if err != nil {
		return nil, rpcError(err)
	}
	if profile.Name == from {
		return nil, precondition("the item is already on placement " + from)
	}
	if caller(ctx).principal.item() {
		current, err := s.itemIsolation(ctx, id)
		if err != nil {
			return nil, rpcError(err)
		}
		if model.IsolationRank(profile.Isolation) < model.IsolationRank(current) {
			return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("an agent cannot move an item from %s isolation to %s", current, profile.Isolation))
		}
	}
	if err := s.App.CheckAccountOn(ctx, resolve(id), profile.Name); err != nil {
		return nil, rpcError(err)
	}
	if err := s.confirmTerminal(ctx, id, req.Msg.ConfirmAttachedTerminal); err != nil {
		return nil, rpcError(err)
	}
	running, err := s.App.AgentRuntimeStatus(ctx, resolve(id))
	if err != nil {
		return nil, rpcError(err)
	}
	if running.Online && !req.Msg.Force && s.App.AgentBusy(ctx, id) {
		return nil, precondition("agent is busy")
	}
	value := item(c.Manifest, c.Revision)
	job := s.startJob(ctx, "move_item", id, value.Repository.Id, func(ctx context.Context, j *jobRun) error {
		unlock := s.lock(id)
		defer unlock()
		// The agent may have started or stopped while the job waited.
		running, err := s.App.AgentRuntimeStatus(ctx, resolve(id))
		if err != nil {
			return err
		}
		warn := func(warnings []string) {
			j.change(func(v *v1.Job) { v.Warnings = append(v.Warnings, warnings...) })
		}
		j.phase("leaving " + from)
		moved, err := s.App.Move(ctx, resolve(id), app.MoveOptions{Placement: profile.Name, Force: req.Msg.Force})
		warn(moved.Warnings)
		if err != nil {
			return rpcError(err)
		}
		// An active item that has worked gets its checkout, also when an
		// earlier move left it without one.
		if m := moved.Manifest; m.State != model.StateActive || !m.Checkout.EverMaterialized() {
			return nil
		}
		completed := []string{"moved item to " + profile.Name}
		fail := func(err error) error {
			return partial(fmt.Errorf("%w; the item is on placement %s: start it to try again, or move it back to %s", err, profile.Name, from), id, completed...)
		}
		j.phase("claiming workspace on " + profile.Name)
		claimed, err := s.App.EnsureWorkItemWorkspace(ctx, resolve(id))
		if err != nil {
			return fail(err)
		}
		warn(claimed.Warnings)
		completed = append(completed, "claimed workspace")
		j.phase("setting up checkout")
		if _, err := s.App.SetupWorkspace(ctx, resolve(id), false); err != nil {
			return fail(err)
		}
		completed = append(completed, "set up workspace")
		if !running.Online || running.Runtime == nil {
			return nil
		}
		j.phase("starting agent")
		if _, err := s.startAgent(ctx, id, modeValue(running.Runtime.Mode)); err != nil {
			return fail(err)
		}
		return nil
	})
	return response(&v1.MoveItemResponse{Item: value, Job: job}, nil)
}
func (s *Server) CloseItem(ctx context.Context, req *connect.Request[v1.CloseItemRequest]) (*connect.Response[v1.CloseItemResponse], error) {
	if req.Msg.Resolution < 1 || req.Msg.Resolution > 3 {
		return nil, invalid("closing requires a resolution")
	}
	c, err := s.canonical(ctx, req.Msg.ItemId, req.Msg.ExpectedRevision)
	if err != nil {
		return nil, rpcError(err)
	}
	value := item(c.Manifest, c.Revision)
	if value.State == v1.ItemState_ITEM_STATE_CLOSED {
		return s.closeItem(ctx, req)
	}
	if err := s.confirmTerminal(ctx, value.Id, req.Msg.ConfirmAttachedTerminal); err != nil {
		return nil, rpcError(err)
	}
	runtime, err := s.App.AgentRuntimeStatus(ctx, resolve(value.Id))
	if err != nil {
		return nil, rpcError(err)
	}
	if !req.Msg.Force && runtime.Online && s.App.AgentBusy(ctx, value.Id) {
		return nil, precondition("agent is busy")
	}
	job := s.startJobKey(ctx, "close_item", "close_item:"+req.Msg.Resolution.String(), value.Id, value.Repository.Id, func(ctx context.Context, j *jobRun) error {
		unlock := s.lock(value.Id)
		defer unlock()
		j.phase("closing item")
		result, err := s.closeItem(ctx, req)
		if err == nil {
			j.change(func(v *v1.Job) { v.Warnings = result.Msg.Warnings })
			s.returnDelegations(value.Id)
		}
		return err
	})
	return response(&v1.CloseItemResponse{Item: value, Job: job}, nil)
}

func (s *Server) PlanClose(ctx context.Context, req *connect.Request[v1.PlanCloseRequest]) (*connect.Response[v1.PlanCloseResponse], error) {
	m, err := s.App.Store.LoadManifest(req.Msg.ItemId)
	if err != nil {
		return nil, rpcError(err)
	}
	out := &v1.PlanCloseResponse{}
	if m.State == model.StateClosed {
		return response(out, nil)
	}
	runtime, err := s.App.AgentRuntimeStatus(ctx, resolve(m.ID))
	if err != nil {
		return nil, rpcError(err)
	}
	out.AbortsTurn = runtime.Online && s.App.AgentBusy(ctx, m.ID)
	// Closing commits what is uncommitted now, so the plan reads it now.
	changes, err := s.App.CurrentUncommittedChanges(ctx, resolve(m.ID))
	if err != nil {
		return nil, rpcError(err)
	}
	out.Commits, out.RemovesAttachedCopies = changes.Files, changes.Attached
	status, err := s.App.ControlStatus(ctx, resolve(m.ID))
	if err != nil {
		return nil, rpcError(err)
	}
	out.AttachedTerminalClients = uint32(status.TerminalClients)
	if o := s.observation(ctx, m); o.BranchMismatch {
		out.CheckoutProblem = "the checkout is on another branch"
	} else if o.WorktreeStatus == v1.WorktreeStatus_WORKTREE_STATUS_PROBLEM {
		out.CheckoutProblem = o.WorktreeReason
		if out.CheckoutProblem == "" {
			out.CheckoutProblem = "the checkout has a problem"
		}
	}
	return response(out, nil)
}
