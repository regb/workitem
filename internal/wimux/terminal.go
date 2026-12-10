package wimux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func interactive(cfg Config) bool {
	if cfg.Interactive != nil {
		return cfg.Interactive()
	}
	// A popup or run-shell binding may redirect output but still names the
	// tmux client to move.
	if cfg.Env["WI_TMUX_CLIENT"] != "" {
		return true
	}
	in, ok := cfg.Stdin.(*os.File)
	if !ok {
		return false
	}
	out, ok := cfg.Stdout.(*os.File)
	return ok && terminalFile(in) && terminalFile(out)
}

// open shows an item's agent in its terminal, starting the agent in TUI
// mode without a message when it is not running.
func open(ctx context.Context, cfg Config, id string, take, jsonOut bool) error {
	view, err := cfg.API.Agents.GetAgent(ctx, terminalRequest(cfg, &v1.GetAgentRequest{ItemId: id}))
	if err != nil {
		return err
	}
	if !view.Msg.GetAgent().GetOnline() {
		started, err := cfg.API.Lifecycle.StartItem(ctx, request(cfg, &v1.StartItemRequest{ItemId: id, Start: &v1.StartOptions{Mode: v1.AgentMode_AGENT_MODE_TUI, SendNothing: true}}))
		if err != nil {
			return err
		}
		if err := waitJob(ctx, cfg, started.Msg.Job); err != nil {
			return err
		}
	}
	return enter(ctx, cfg, id, take, jsonOut)
}

// enter takes control as a terminal client where it can, marks the
// conversation read, and moves the caller's tmux client to the terminal the
// daemon reports. With --json it prints the agent and attaches nothing.
func enter(ctx context.Context, cfg Config, id string, take, jsonOut bool) error {
	view, err := cfg.API.Agents.GetAgent(ctx, terminalRequest(cfg, &v1.GetAgentRequest{ItemId: id}))
	if err != nil {
		return err
	}
	if view.Msg.Agent == nil {
		return errors.New("agent status is unavailable")
	}
	control, err := cfg.API.Control.GetControl(ctx, terminalRequest(cfg, &v1.GetControlRequest{ItemId: id, ClientId: clientID(cfg)}))
	if err != nil {
		return err
	}
	plan := control.Msg.GetControl().GetPlan()
	if plan.GetNeedsConfirmation() && !take {
		if view.Msg.Agent.Terminal == nil {
			return takeoverNeeded(plan)
		}
		fmt.Fprintln(cfg.Stderr, "read-only: "+takeoverReasons(plan)+"; use wimux switch --take")
	} else {
		acquired, err := cfg.API.Control.AcquireControl(ctx, terminalRequest(cfg, &v1.AcquireControlRequest{ItemId: id, ClientId: clientID(cfg), StartAgent: true, Confirm: take, PlanToken: plan.GetPlanToken()}))
		if err != nil {
			return err
		}
		if err := waitJob(ctx, cfg, acquired.Msg.Job); err != nil {
			// The agent may have started a turn while control was taken,
			// such as on a background task finishing: the daemon gave the
			// control back rather than abort it unasked. Say so as a plan
			// read now would.
			if !take {
				if again, e := cfg.API.Control.GetControl(ctx, terminalRequest(cfg, &v1.GetControlRequest{ItemId: id, ClientId: clientID(cfg)})); e == nil && again.Msg.GetControl().GetPlan().GetNeedsConfirmation() {
					return takeoverNeeded(again.Msg.Control.GetPlan())
				}
			}
			return err
		}
		// Taking control may have replaced a headless agent with a TUI.
		view, err = cfg.API.Agents.GetAgent(ctx, terminalRequest(cfg, &v1.GetAgentRequest{ItemId: id}))
		if err != nil {
			return err
		}
	}
	target := view.Msg.GetAgent().GetTerminal()
	if target == nil {
		return errors.New("agent has no terminal")
	}
	if _, err := cfg.API.Items.MarkRead(ctx, request(cfg, &v1.MarkReadRequest{ItemId: id})); err != nil {
		return err
	}
	markLeftRead(ctx, cfg, id)
	if jsonOut {
		return emit(cfg, view.Msg)
	}
	if !interactive(cfg) {
		fmt.Fprintf(cfg.Stdout, "terminal: %s\n", strings.Join(tmuxTarget(cfg, target), " "))
		return nil
	}
	argv := tmuxTarget(cfg, target)
	if cfg.RunTmux != nil {
		return cfg.RunTmux(ctx, argv)
	}
	command := exec.CommandContext(ctx, "tmux", argv...)
	command.Stdin, command.Stdout, command.Stderr = cfg.Stdin, cfg.Stdout, cfg.Stderr
	return command.Run()
}

// markLeftRead marks the item being left read, unless it was explicitly
// marked unread: leaving a conversation means it was seen.
func markLeftRead(ctx context.Context, cfg Config, entered string) {
	current, err := resolve(ctx, cfg, "")
	if err != nil || current == entered {
		return
	}
	previous, err := cfg.API.Items.GetItem(ctx, request(cfg, &v1.GetItemRequest{ItemId: current}))
	if err != nil {
		return
	}
	activity := previous.Msg.GetObservation().GetActivity()
	if activity.GetLastUnreadAt() != nil && (activity.GetLastReadAt() == nil || activity.LastUnreadAt.AsTime().After(activity.LastReadAt.AsTime())) {
		return
	}
	if _, err := cfg.API.Items.MarkRead(ctx, request(cfg, &v1.MarkReadRequest{ItemId: current})); err != nil {
		fmt.Fprintln(cfg.Stderr, "warning: could not mark previous item read:", err)
	}
}

// takeoverReasons says what taking control would do, as the daemon plans it.
func takeoverReasons(plan *v1.ControlPlan) string {
	if reasons := plan.GetReasons(); len(reasons) > 0 {
		return strings.Join(reasons, "; ")
	}
	return "another client controls this agent"
}

// takeoverNeeded refuses a switch that would need confirming.
func takeoverNeeded(plan *v1.ControlPlan) error {
	return fmt.Errorf("%s; use wimux switch --take to take control anyway", takeoverReasons(plan))
}

// tmuxTarget is the tmux command that shows a terminal: switch the client
// named by WI_TMUX_CLIENT or the one this process runs in, else attach.
func tmuxTarget(cfg Config, target *v1.Terminal) []string {
	client := strings.TrimSpace(cfg.Env["WI_TMUX_CLIENT"])
	argv := []string{}
	if target.TmuxSocket != "" {
		argv = append(argv, "-S", target.TmuxSocket)
	}
	destination := target.Session
	if target.Window != "" {
		destination += ":" + target.Window
	}
	if cfg.Env["TMUX"] != "" || client != "" {
		argv = append(argv, "switch-client")
		if client != "" {
			argv = append(argv, "-c", client)
		}
		return append(argv, "-t", destination)
	}
	return append(argv, "attach-session", "-t", destination)
}
