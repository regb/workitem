package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/config"
	"github.com/regb/workitem/internal/model"
)

const (
	defaultAgentRuntimeReadyInterval = 100 * time.Millisecond
)

// AgentStartupMessage selects an explicit override, global configuration, or
// the built-in initial message. Task descriptions are never used as messages.
func (a *App) AgentStartupMessage(override string) string {
	if message := strings.TrimSpace(override); message != "" {
		return message
	}
	if message := strings.TrimSpace(a.AgentConfig.StartupMessage); message != "" {
		return message
	}
	return config.DefaultStartupMessage
}

// AgentStartTimeout is the one allowance for an agent's start, from its
// launch until its first message is delivered. Creating its slot and setting
// up its checkout come before and have bounds of their own.
func (a *App) AgentStartTimeout() time.Duration {
	if a.AgentRuntimeReadyTimeout != 0 {
		return a.AgentRuntimeReadyTimeout
	}
	return driverprotocol.StartTimeout
}

// ErrNoStartupPrompts reports an agent that runs but takes no messages from
// wi: its task is typed in its own interface.
var ErrNoStartupPrompts = errors.New("agent driver does not support startup prompts; enter its native interface and type the task instead")

// WaitForAgentStarted also accepts native TUI drivers without prompt control.
func (a *App) WaitForAgentStarted(ctx context.Context, itemID string, runtime *model.AgentRuntime) error {
	return a.waitForAgentAvailable(ctx, itemID, runtime, false, a.AgentStartTimeout())
}

// WaitForAgentPrompts waits, up to timeout, until a started agent takes
// prompts: its control socket is in place. A driver may report itself
// started before its agent listens: Pi's TUI bridge opens the socket only
// once Pi has started its session, which a cold start in a sandbox makes take
// seconds. A startup message sent before then was refused, and lost.
func (a *App) WaitForAgentPrompts(ctx context.Context, itemID string, runtime *model.AgentRuntime, timeout time.Duration) error {
	return a.waitForAgentAvailable(ctx, itemID, runtime, true, timeout)
}

// AgentTakesPrompts reports whether a runtime takes prompts now.
func (a *App) AgentTakesPrompts(itemID string, runtime *model.AgentRuntime) bool {
	if runtime == nil || !runtime.Capabilities.Prompt {
		return false
	}
	_, err := os.Stat(a.runtimeControlSocketPath(itemID, runtime))
	return err == nil
}
func (a *App) waitForAgentRuntimeReady(ctx context.Context, itemID string, runtime *model.AgentRuntime) error {
	return a.waitForAgentAvailable(ctx, itemID, runtime, true, a.AgentStartTimeout())
}

// runtimeProcessGone reports a runtime whose process ended without saying so
// in its record: the host process the record names, or, before a terminal's
// host has written its own, the window it was launched in.
func (a *App) runtimeProcessGone(ctx context.Context, itemID string, runtime *model.AgentRuntime) bool {
	if runtime.HostPID > 0 {
		return a.Process != nil && !a.primaryAgentService().ObserveOwnership(runtime).ProcessAlive
	}
	if runtime.Mode != string(agent.ModeTUI) || runtime.State != model.AgentRuntimeStarting || a.Tmux == nil {
		return false
	}
	m, err := a.Store.LoadManifest(itemID)
	if err != nil {
		return false
	}
	// tmux answers for another window of the session when this one is gone.
	pane, err := a.Tmux.PaneInfo(ctx, m.TerminalSessionName()+":agent")
	return err != nil || pane.WindowName != "agent"
}

func (a *App) waitForAgentAvailable(ctx context.Context, itemID string, runtime *model.AgentRuntime, requirePrompt bool, timeout time.Duration) error {
	if runtime == nil {
		return fmt.Errorf("agent runtime metadata is unavailable")
	}
	interval := a.AgentRuntimeReadyInterval
	if interval <= 0 {
		interval = defaultAgentRuntimeReadyInterval
	}
	socketPath := a.runtimeControlSocketPath(itemID, runtime)
	if socketPath == "" {
		return fmt.Errorf("agent runtime %s has no control socket", runtime.ID)
	}
	// gone counts the looks in a row that found the process gone. One is not
	// enough: a host ending normally exits just after recording why, and an
	// inspection may fail.
	gone := 0
	ready := func() (bool, error) {
		current, err := a.Store.LoadAgentRuntime(itemID)
		if err != nil {
			return false, err
		}
		if current == nil {
			return false, fmt.Errorf("agent runtime %s metadata disappeared", runtime.ID)
		}
		if current.ID != runtime.ID || current.WorkItemID != itemID {
			return false, fmt.Errorf("agent runtime ownership changed before accepting the initial prompt")
		}
		if current.State == model.AgentRuntimeProblem || current.State == model.AgentRuntimeStopped {
			if current.Problem != "" {
				return false, fmt.Errorf("agent runtime %s is %s before accepting the initial prompt: %s", runtime.ID, current.State, current.Problem)
			}
			return false, fmt.Errorf("agent runtime %s is %s before accepting the initial prompt", runtime.ID, current.State)
		}
		if !a.runtimeProcessGone(ctx, itemID, current) {
			gone = 0
		} else if gone++; gone >= 3 {
			return false, fmt.Errorf("agent runtime %s exited before accepting the initial prompt; inspect %s", runtime.ID, a.runtimeLogPath(itemID, runtime))
		}
		if !requirePrompt && current.State == model.AgentRuntimeRunning && (current.Capabilities.NativeTUI || current.Capabilities.Headless) {
			return true, nil
		}
		if _, err := os.Stat(socketPath); err == nil {
			if current.Capabilities.Prompt {
				return true, nil
			}
			// The host is running while bootstrap is still in progress. Empty
			// capabilities do not establish that the driver lacks prompt support.
			if current.State == model.AgentRuntimeRunning && (current.Capabilities.NativeTUI || current.Capabilities.Headless) {
				return false, ErrNoStartupPrompts
			}
		}
		return false, nil
	}
	if ok, err := ready(); err != nil {
		return err
	} else if ok {
		return nil
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
		if ok, err := ready(); err != nil {
			return err
		} else if ok {
			return nil
		}
	}
	logPath := a.runtimeLogPath(itemID, runtime)
	return fmt.Errorf("agent runtime %s did not become ready within %s; inspect %s", runtime.ID, timeout, logPath)
}
