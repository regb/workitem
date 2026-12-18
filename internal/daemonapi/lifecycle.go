package daemonapi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/proto"
)

func (s *Server) startItem(ctx context.Context, itemID string, options *v1.StartOptions, expected uint32) (*v1.StartItemResponse, error) {
	if err := validateStart(options); err != nil {
		return nil, err
	}
	if options == nil {
		options = &v1.StartOptions{}
	} else {
		options = proto.Clone(options).(*v1.StartOptions)
	}
	current, err := s.canonical(ctx, itemID, expected)
	if err != nil {
		return nil, err
	}

	var record *v1.PromptRenderRecord
	var warnings []string
	if options.PromptTemplate != nil {
		if options.Prompt != "" || options.SendNothing {
			return nil, invalid("prompt_template conflicts with prompt or send_nothing")
		}
		rendered, err := s.renderRecordedItemPrompt(ctx, options.PromptTemplate, current.Manifest.Repository.ID, itemID, current.Manifest.About)
		if err != nil {
			return nil, err
		}
		record = rendered.RenderRecord
		warnings = rendered.Warnings
		options.Prompt = rendered.Body
		options.PromptTemplate = nil
		if err := validateStart(options); err != nil {
			return nil, err
		}
	}
	if current.Manifest.State == model.StateClosed {
		return nil, precondition("closed item must be reopened first")
	}
	if options.PlacementProfile != "" {
		if current.Manifest.Checkout.EverMaterialized() {
			return nil, precondition("placement can only be selected before the first workspace claim")
		}
		profile, err := s.resolvePlacementProfile(ctx, options.PlacementProfile, current.Manifest.Repository.ID)
		if err != nil {
			return nil, err
		}
		m := current.Manifest
		m.Checkout.Specification.Executor = profile.Name
		if err := s.App.Store.SaveManifest(ctx, m); err != nil {
			return nil, rpcError(err)
		}
		expected = 0
	}
	// Only a start that activated the item reports doing so.
	activated := []string{}
	if current.Manifest.State == model.StateBacklog {
		activated = append(activated, "activated item")
		if _, err := s.SetItemState(ctx, connect.NewRequest(&v1.SetItemStateRequest{ItemId: itemID, State: v1.ItemState_ITEM_STATE_ACTIVE, ExpectedRevision: expected, OverrideCapacity: options.OverrideCapacity})); err != nil {
			return nil, err
		}
	}
	who := caller(ctx)
	key := options.ClientMessageId
	if key == "" {
		if options.SendNothing {
			key = "resume:" + mode(options.Mode)
		} else {
			key = id()
		}
	}
	job := s.startJobKey(ctx, "start_item", "start_item:"+key, itemID, "", func(ctx context.Context, j *jobRun) error {
		ctx = context.WithValue(ctx, identityKey{}, who)
		unlock := s.lock(itemID)
		defer unlock()
		j.phase("claiming workspace")
		completed := append([]string(nil), activated...)
		if _, err := s.requireActive(ctx, itemID); err != nil {
			return partial(err, itemID, completed...)
		}
		var refreshed app.StartRefreshResult
		if options.Refresh {
			j.phase("refreshing from upstream")
			var err error
			refreshed, err = s.App.RefreshItemStart(ctx, resolve(itemID))
			j.change(func(v *v1.Job) { v.Warnings = append(v.Warnings, refreshed.Warnings...) })
			if err != nil {
				return partial(err, itemID, completed...)
			}
			completed = append(completed, "refreshed branch to "+refreshed.To)
		}
		if err := s.requireWorkspacePlacement(ctx, itemID); err != nil {
			return partial(err, itemID, completed...)
		}
		if _, err := s.App.EnsureWorkItemWorkspace(ctx, resolve(itemID)); err != nil {
			return partial(err, itemID, completed...)
		}
		completed = append(completed, "claimed workspace")
		j.phase("setting up checkout")
		if options.SkipSetup {
			ctx = app.WithSkipSetup(ctx)
		}
		if _, err := s.App.SetupWorkspace(ctx, resolve(itemID), false); err != nil {
			return partial(err, itemID, completed...)
		}
		completed = append(completed, "set up workspace")
		j.phase("starting agent")
		if err := s.startAgent(ctx, itemID, options.Mode); err != nil {
			return partial(err, itemID, completed...)
		}
		if options.SendNothing && refreshed.Message() == "" {
			return nil
		}
		// A new agent is busy, or not yet observed, while it starts; its first
		// prompt waits until it is idle rather than being refused. An
		// observation from before the start can look idle a moment too
		// early, so a prompt refused as busy waits again, within the bound.
		text := s.App.AgentStartupMessage(options.Prompt)
		if notice := refreshed.Message(); notice != "" {
			text = notice + "\n\n" + text
		}
		deadline := time.Now().Add(agentStartIdleTimeout)
		// Started is not yet listening: wait until the agent takes prompts.
		j.phase("waiting for the agent")
		if runtime, err := s.App.Store.LoadAgentRuntime(itemID); err != nil {
			return partial(err, itemID, append(completed, "started agent")...)
		} else if runtime != nil {
			if err := s.App.WaitForAgentPrompts(ctx, itemID, runtime, time.Until(deadline)); err != nil {
				return partial(err, itemID, append(completed, "started agent")...)
			}
		}
		for {
			j.phase("waiting for the agent")
			s.waitAgentIdle(ctx, itemID, time.Until(deadline))
			j.phase("delivering startup message")
			err := s.send(ctx, &v1.SendMessageRequest{ItemId: itemID, Text: text, Images: options.Images, Delivery: v1.Delivery_DELIVERY_PROMPT, ClientMessageId: options.ClientMessageId, StartMode: options.Mode})
			if err == nil || !agentBusy(err) || !time.Now().Before(deadline) || ctx.Err() != nil {
				return partial(err, itemID, append(completed, "started agent")...)
			}
			select {
			case <-ctx.Done():
				return partial(ctx.Err(), itemID, append(completed, "started agent")...)
			case <-time.After(250 * time.Millisecond):
			}
		}
	})
	value, err := s.item(ctx, itemID)
	if err != nil {
		return nil, partial(err, itemID, activated...)
	}
	return &v1.StartItemResponse{Item: value, Job: job, RenderRecord: record, Warnings: warnings}, nil
}
func (s *Server) StartItem(ctx context.Context, req *connect.Request[v1.StartItemRequest]) (*connect.Response[v1.StartItemResponse], error) {
	out, err := s.startItem(ctx, req.Msg.ItemId, req.Msg.Start, req.Msg.ExpectedRevision)
	return response(out, err)
}
func (s *Server) CreateAndStartItem(ctx context.Context, req *connect.Request[v1.CreateAndStartItemRequest]) (*connect.Response[v1.CreateAndStartItemResponse], error) {
	if req.Msg.Item == nil {
		return nil, invalid("item is required")
	}
	if err := validateStart(req.Msg.Start); err != nil {
		return nil, err
	}
	created, err := s.CreateItem(ctx, connect.NewRequest(req.Msg.Item))
	if err != nil {
		return nil, err
	}
	unlock := s.lock(created.Msg.Item.Id)
	defer unlock()
	options := req.Msg.Start
	if req.Msg.Item.PromptTemplate != nil {
		if options == nil {
			options = &v1.StartOptions{}
		} else {
			options = proto.Clone(options).(*v1.StartOptions)
		}
		if options.Prompt == "" && options.PromptTemplate == nil && !options.SendNothing {
			options.Prompt, err = coordinator.ReadEditDescription(s.App.Store, created.Msg.Item.Id)
			if err != nil {
				return nil, partial(err, created.Msg.Item.Id, "created item")
			}
		}
	}
	started, err := s.startItem(ctx, created.Msg.Item.Id, options, 0)
	if err != nil {
		return nil, partial(err, created.Msg.Item.Id, "created item")
	}
	if started.RenderRecord == nil {
		started.RenderRecord = created.Msg.Item.RenderRecord
	}
	return response(&v1.CreateAndStartItemResponse{Item: started.Item, Job: started.Job, RenderRecord: started.RenderRecord, Warnings: append(created.Msg.Warnings, started.Warnings...)}, nil)
}
func (s *Server) shelveItem(ctx context.Context, req *connect.Request[v1.ShelveItemRequest]) (*connect.Response[v1.ShelveItemResponse], error) {
	if err := s.confirmTerminal(ctx, req.Msg.ItemId, req.Msg.ConfirmAttachedTerminal); err != nil {
		return nil, rpcError(err)
	}
	result, err := s.App.ShelveWith(ctx, resolve(req.Msg.ItemId), app.ShelveOptions{Destroy: req.Msg.Destroy})
	if err != nil {
		// Shelving keeps nothing it did when it fails; its warnings explain.
		return nil, rpcError(withWarnings(err, result.Warnings))
	}
	value, err := s.item(ctx, req.Msg.ItemId)
	return response(&v1.ShelveItemResponse{Item: value, Warnings: result.Warnings}, err)
}
func (s *Server) closeItem(ctx context.Context, req *connect.Request[v1.CloseItemRequest]) (*connect.Response[v1.CloseItemResponse], error) {
	r := req.Msg
	if r.Resolution < 1 || r.Resolution > 3 {
		return nil, invalid("closing requires a resolution")
	}
	if err := s.confirmTerminal(ctx, r.ItemId, r.ConfirmAttachedTerminal); err != nil {
		return nil, rpcError(err)
	}
	commit := ""
	completed := []string{}
	if r.CommitChanges {
		if !r.Force && s.App.AgentBusy(ctx, r.ItemId) {
			return nil, precondition("agent is busy")
		}
		if _, err := s.App.StopAgentRuntime(ctx, resolve(r.ItemId), r.Force); err != nil {
			return nil, rpcError(err)
		}
		if err := s.App.WaitForAgentStopped(ctx, r.ItemId); err != nil {
			return nil, partial(err, r.ItemId, "requested agent shutdown")
		}
		completed = append(completed, "stopped agent")
		current, err := s.App.Store.LoadManifest(r.ItemId)
		if err != nil {
			return nil, rpcError(err)
		}
		if current.Checkout.Claim != nil {
			var err error
			commit, _, err = s.App.CommitWorkItemWorkspace(ctx, resolve(r.ItemId), "")
			if err != nil {
				return nil, partial(err, r.ItemId, completed...)
			}
			if commit != "" {
				completed = append(completed, "committed workspace changes")
			}
		}
	}
	result, err := s.App.Close(ctx, resolve(r.ItemId), app.CloseOptions{Resolution: resolutionName(r.Resolution), Force: r.Force, Destroy: r.Destroy})
	if err != nil {
		return nil, partial(withWarnings(err, result.Warnings), r.ItemId, completed...)
	}
	value, err := s.item(ctx, r.ItemId)
	return response(&v1.CloseItemResponse{Item: value, Commit: commit, Warnings: result.Warnings}, err)
}
func (s *Server) ReopenItem(ctx context.Context, req *connect.Request[v1.ReopenItemRequest]) (*connect.Response[v1.ReopenItemResponse], error) {
	c, err := s.canonical(ctx, req.Msg.ItemId, req.Msg.ExpectedRevision)
	if err != nil {
		return nil, rpcError(err)
	}
	if c.Manifest.State == model.StateActive {
		return nil, precondition("item is already active")
	}
	if _, err := s.SetItemState(ctx, connect.NewRequest(&v1.SetItemStateRequest{ItemId: req.Msg.ItemId, State: v1.ItemState_ITEM_STATE_BACKLOG})); err != nil {
		return nil, err
	}
	if req.Msg.Start {
		started, err := s.startItem(ctx, req.Msg.ItemId, &v1.StartOptions{SendNothing: true, Mode: req.Msg.Mode}, 0)
		if err != nil {
			return nil, partial(err, req.Msg.ItemId, "reopened item")
		}
		return response(&v1.ReopenItemResponse{Item: started.Item, Job: started.Job}, nil)
	}
	value, err := s.item(ctx, req.Msg.ItemId)
	return response(&v1.ReopenItemResponse{Item: value}, err)
}

// agentStartIdleTimeout bounds how long a start waits for its new agent to be
// idle before delivering the first prompt anyway.
const agentStartIdleTimeout = 2 * time.Minute

// waitAgentIdle waits until the item's agent is observed idle, the timeout
// passes, or ctx ends. Delivery reports any refusal that remains.
func (s *Server) waitAgentIdle(ctx context.Context, itemID string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for s.App.AgentBusy(ctx, itemID) && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// withWarnings adds what an operation warned about to its error, keeping the
// error's kind: warnings are not steps it completed.
func withWarnings(err error, warnings []string) error {
	if len(warnings) == 0 {
		return err
	}
	return fmt.Errorf("%w (%s)", err, strings.Join(warnings, "; "))
}
