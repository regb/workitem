package primaryagent

import (
	"context"
	"errors"
	"fmt"

	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
)

type StopResult struct {
	WorkItemID string              `json:"work_item_id"`
	Changed    bool                `json:"changed"`
	Runtime    *model.AgentRuntime `json:"runtime,omitempty"`
	Warnings   []string            `json:"warnings"`
}

func (s *Service) Prepare(ctx context.Context, m model.Manifest, session model.Conversation, mode agent.Mode) (model.AgentRuntime, error) {
	if !mode.Valid() {
		return model.AgentRuntime{}, fmt.Errorf("invalid agent runtime mode %q", mode)
	}
	if existing, err := s.store.LoadAgentRuntime(m.ID); err != nil {
		return model.AgentRuntime{}, err
	} else if s.ObserveOwnership(existing).ProcessAlive {
		return model.AgentRuntime{}, fmt.Errorf("agent runtime %s is already active in %s mode; stop it before starting %s mode", existing.ID, existing.Mode, mode)
	}
	now := s.now()
	runtimeID := fmt.Sprintf("%s-%d", mode, now.UnixNano())
	runtime := model.AgentRuntime{ID: runtimeID, WorkItemID: m.ID, Mode: string(mode), State: model.AgentRuntimeStarting, ConversationID: session.ID, Executor: m.Checkout.Specification.Executor, StartedAt: now, UpdatedAt: now}
	if s.Profile != nil {
		runtime.Profile, runtime.Account = s.Profile(m)
		runtime.Placement = m.PlacementProfileName()
	}
	if claim := m.Checkout.Claim; claim != nil {
		runtime.Executor = claim.Executor
		runtime.WorkspaceClaimID = claim.ID
		runtime.WorkspaceClaimGeneration = claim.Generation
	}
	if err := s.store.SaveAgentRuntime(ctx, m.ID, runtime); err != nil {
		return model.AgentRuntime{}, err
	}
	if err := s.mintCredential(m.ID, &runtime); err != nil {
		return model.AgentRuntime{}, fmt.Errorf("issue the agent's credential: %w", err)
	}
	_ = s.store.AppendEvent(ctx, m.ID, model.NewEvent(now, "agent_runtime.prepared", "wi", map[string]any{"runtime_id": runtime.ID, "mode": runtime.Mode, "conversation_id": runtime.ConversationID, "workspace_claim_id": runtime.WorkspaceClaimID, "workspace_claim_generation": runtime.WorkspaceClaimGeneration}))
	return runtime, nil
}

// mintCredential gives the runtime its item credential: a file only its
// agent is told about, whose hash the daemon keeps. Recording the new hash
// ends the previous runtime's credential.
func (s *Service) mintCredential(itemID string, runtime *model.AgentRuntime) error {
	if s.Credentials == nil {
		return nil
	}
	return s.Credentials.IssueItemCredential(itemID, runtime.ID, s.CredentialPath(itemID, runtime))
}

// ErrBusy marks a stop refused because the agent is working and the caller
// did not ask to abort its turn.
var ErrBusy = errors.New("primary agent is busy")

func (s *Service) Stop(ctx context.Context, opts contract.ResolveOptions, force bool) (StopResult, error) {
	m, err := s.resolve(ctx, opts)
	if err != nil {
		return StopResult{}, err
	}
	runtime, err := s.store.LoadAgentRuntime(m.ID)
	if err != nil {
		return StopResult{}, err
	}
	result := StopResult{WorkItemID: m.ID, Runtime: runtime, Warnings: []string{}}
	ownership := s.ObserveOwnership(runtime)
	if !ownership.ProcessAlive {
		return result, nil
	}
	if !force && s.busy != nil {
		busy, err := s.busy(ctx, m.ID)
		if err != nil {
			return result, err
		}
		if busy {
			return result, fmt.Errorf("%w; wait for it to settle or pass --force to abort before stopping", ErrBusy)
		}
	}
	now := s.now()
	// A forced stop ends the runtime whatever its abort does: an abort the
	// driver cannot deliver or confirm, or one already awaiting confirmation,
	// is reported and the shutdown goes on; a shutdown the driver refuses
	// ends the verified process group.
	if force && runtime.Connection != "" {
		// Nothing reaches the agent: end what runs of it here. In the slot it
		// stops at its orphan timeout, or when the slot is used again.
		return s.forceTerminate(ctx, m.ID, runtime, result, ownership, "the agent's slot is out of reach: it stops there once its orphan timeout passes, or when the item's agent starts again or its slot is released", ErrUnreachable)
	}
	if force && runtime.Capabilities.Cancel {
		abort := agent.ControlCommand{ID: fmt.Sprintf("abort-%d", now.UnixNano()), Type: agent.CommandAbort, Actor: "operator", CreatedAt: now}
		if err := s.SubmitControl(ctx, m.ID, *runtime, abort); err != nil {
			if errors.Is(err, agent.ErrControlSocketUnavailable) {
				return s.forceTerminate(ctx, m.ID, runtime, result, ownership, "control socket unavailable", err)
			}
			result.Warnings = append(result.Warnings, "abort before stopping failed: "+err.Error())
		}
	}
	shutdown := agent.ControlCommand{ID: fmt.Sprintf("shutdown-%d", now.UnixNano()), Type: agent.CommandShutdown, Actor: "operator", CreatedAt: now, RequireIdle: !force && runtime.Capabilities.IdleGuard}
	if err := s.SubmitControl(ctx, m.ID, *runtime, shutdown); err != nil {
		if force {
			reason := "driver refused shutdown"
			if errors.Is(err, agent.ErrControlSocketUnavailable) {
				reason = "control socket unavailable"
			}
			return s.forceTerminate(ctx, m.ID, runtime, result, ownership, reason, err)
		}
		return result, err
	}
	result.Changed = true
	result.Warnings = append(result.Warnings, "driver accepted runtime shutdown")
	current, err := s.store.LoadAgentRuntime(m.ID)
	if err != nil {
		return result, err
	}
	if current == nil || current.ID != runtime.ID {
		return result, fmt.Errorf("runtime owner changed after shutdown handoff")
	}
	if current.State == model.AgentRuntimeStopped {
		result.Runtime = current
		return result, nil
	}
	runtime = current
	runtime.State, runtime.UpdatedAt = model.AgentRuntimeStopping, now
	if err := s.store.SaveAgentRuntime(ctx, m.ID, *runtime); err != nil {
		return result, err
	}
	result.Changed, result.Runtime = true, runtime
	return result, nil
}

func (s *Service) TerminateVerified(ctx context.Context, itemID string, runtime *model.AgentRuntime, warning string) (StopResult, error) {
	result := StopResult{WorkItemID: itemID, Runtime: runtime, Warnings: []string{}}
	ownership := s.ObserveOwnership(runtime)
	if !ownership.ProcessAlive {
		return result, nil
	}
	if runtime.WorkItemID != itemID {
		return result, fmt.Errorf("agent runtime %s belongs to work item %s, not %s", runtime.ID, runtime.WorkItemID, itemID)
	}
	if !ownership.IdentityVerified {
		return result, fmt.Errorf("refusing to signal agent runtime %s because its process identity cannot be verified", runtime.ID)
	}
	return s.terminateRuntimeGroup(ctx, itemID, runtime, result, warning)
}

// forceTerminate ends a runtime whose control failed during a forced stop,
// when its process identity is verified; otherwise it reports the failure.
func (s *Service) forceTerminate(ctx context.Context, itemID string, runtime *model.AgentRuntime, result StopResult, ownership OwnershipStatus, reason string, cause error) (StopResult, error) {
	if !ownership.IdentityVerified {
		return result, cause
	}
	warning := reason + "; terminated verified agent runtime process group"
	if errors.Is(cause, ErrUnreachable) {
		warning = reason
	} else if reason != "control socket unavailable" {
		warning = reason + " (" + cause.Error() + "); terminated verified agent runtime process group"
	}
	return s.terminateRuntimeGroup(ctx, itemID, runtime, result, warning)
}

// terminateRuntimeGroup force-stops a verified runtime owner whose control channel failed.
func (s *Service) terminateRuntimeGroup(ctx context.Context, itemID string, runtime *model.AgentRuntime, result StopResult, warning string) (StopResult, error) {
	if err := s.process.TerminateGroup(runtime.HostPID); err != nil {
		return result, fmt.Errorf("force-stop agent runtime %s: %w", runtime.ID, err)
	}
	result.Changed, result.Runtime = true, runtime
	result.Warnings = append(result.Warnings, warning)
	now := s.now()
	runtime.State, runtime.UpdatedAt = model.AgentRuntimeStopping, now
	if err := s.store.SaveAgentRuntime(ctx, itemID, *runtime); err != nil {
		return result, err
	}
	return result, nil
}
