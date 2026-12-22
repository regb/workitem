package primaryagent

import (
	"context"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/apperr"
	"os"
	"path/filepath"

	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/app/contract"
	itemlock "github.com/regb/workitem/internal/lock"
	"github.com/regb/workitem/internal/model"
)

type ExecutionSpec struct {
	ConversationLocator string
	Mode                agent.Mode
	CWD                 string
	LogPath             string
	// CredentialPath is the runtime's item credential file, when it has one.
	CredentialPath    string
	WorkItemID        string
	RuntimeID         string
	ControlSocketPath string
	EventSocketPath   string
	ConversationDir   string
}

type ExecuteBackend func(context.Context, ExecutionSpec) error

func (s *Service) Execute(ctx context.Context, itemID, sessionID, runtimeID string, mode agent.Mode, execute ExecuteBackend) (runErr error) {
	if execute == nil {
		return fmt.Errorf("agent backend adapter is not configured")
	}
	if !mode.Valid() {
		return fmt.Errorf("invalid agent runtime mode %q", mode)
	}
	m, err := s.resolve(ctx, contract.ResolveOptions{Selector: itemID})
	if err != nil {
		return err
	}
	session, err := ResolveConversation(m, sessionID)
	if err != nil {
		return err
	}
	runtime, err := s.store.LoadAgentRuntime(m.ID)
	if err != nil {
		return err
	}
	if runtime == nil || runtime.ID != runtimeID || runtime.ConversationID != session.ID || runtime.Mode != string(mode) {
		return fmt.Errorf("agent runtime %s does not match work item %s conversation %s in %s mode", runtimeID, m.ID, session.ID, mode)
	}
	if runtime.WorkspaceClaimID != "" {
		claim := m.Checkout.Claim
		if claim == nil || claim.ID != runtime.WorkspaceClaimID || claim.Generation != runtime.WorkspaceClaimGeneration {
			return apperr.Stalef("agent runtime %s belongs to superseded workspace claim %s generation %d", runtime.ID, runtime.WorkspaceClaimID, runtime.WorkspaceClaimGeneration)
		}
	}
	absolute, err := s.AbsPath(m.ID, session.NativeLocator())
	if err != nil {
		return err
	}
	lock, err := itemlock.TryAcquire(s.LockPath(m.ID, session.ID))
	if err != nil {
		if errors.Is(err, itemlock.ErrLocked) {
			return fmt.Errorf("session %s is already running or locked", session.ID)
		}
		return err
	}
	defer lock.Release()
	cwd := ExecutionCWD(m, s.checkoutPath(m))
	now := s.now()
	runtime.State = model.AgentRuntimeRunning
	runtime.Problem = ""
	runtime.HostPID = os.Getpid()
	if s.process == nil {
		return fmt.Errorf("process inspector is not configured")
	}
	identity, err := s.process.Info(runtime.HostPID)
	if err != nil {
		return fmt.Errorf("inspect agent runtime process identity: %w", err)
	}
	runtime.HostProcessGroup = identity.PGRP
	runtime.HostStartTime = identity.StartTime
	runtime.UpdatedAt = now
	if err := s.store.SaveAgentRuntime(ctx, m.ID, *runtime); err != nil {
		return err
	}
	controlSocketPath := s.ControlSocketPath(m.ID, runtime)
	eventSocketPath := s.EventSocketPath(m.ID, runtime)
	logPath := s.LogPath(m.ID, runtime)
	for _, runtimePath := range []string{controlSocketPath, eventSocketPath, logPath} {
		if runtimePath == "" {
			continue
		}
		// An enclosing slot may write its socket directory, and may have
		// left a link in its place; the directory is wi's to recreate.
		if info, err := os.Lstat(filepath.Dir(runtimePath)); err == nil && info.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(filepath.Dir(runtimePath))
		}
		if err := os.MkdirAll(filepath.Dir(runtimePath), 0o700); err != nil {
			return fmt.Errorf("create agent runtime directory: %w", err)
		}
	}
	defer func() {
		if controlSocketPath != "" {
			_ = os.Remove(controlSocketPath)
		}
		if eventSocketPath != "" {
			_ = os.Remove(eventSocketPath)
		}
		if controlSocketPath != "" {
			_ = os.Remove(filepath.Dir(controlSocketPath))
		}
		stopped := s.now()
		runtime.UpdatedAt = stopped
		runtime.StoppedAt = &stopped
		runtime.State = model.AgentRuntimeStopped
		runtime.HostPID = 0
		runtime.HostProcessGroup = 0
		runtime.HostStartTime = 0
		if runErr != nil {
			runtime.State = model.AgentRuntimeProblem
			runtime.Problem = model.RuntimeProblem(runErr)
			// A slot that stopped its agent, its host out of reach for too
			// long, did as it was told: the agent is stopped, and says why.
			var stopped interface{ AgentStopped() bool }
			if errors.As(runErr, &stopped) && stopped.AgentStopped() {
				runtime.State = model.AgentRuntimeStopped
			}
		}
		_ = s.store.SaveAgentRuntime(context.Background(), m.ID, *runtime)
	}()
	credentialPath := s.CredentialPath(m.ID, runtime)
	if _, err := os.Stat(credentialPath); err != nil {
		credentialPath = ""
	} else {
		// Ended, the runtime's credential no longer works; its file goes.
		defer os.Remove(credentialPath)
	}
	return execute(ctx, ExecutionSpec{ConversationLocator: absolute, Mode: mode, CWD: cwd, LogPath: logPath, CredentialPath: credentialPath, WorkItemID: m.ID, RuntimeID: runtime.ID, ControlSocketPath: controlSocketPath, EventSocketPath: eventSocketPath, ConversationDir: s.ConversationDir(m.ID, session)})
}
