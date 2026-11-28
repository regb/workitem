package app

import (
	"context"
	"fmt"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"io"

	"github.com/regb/workitem/internal/agent"
)

// RunCommand runs shell code in the item's checkout as a terminal the
// person opened there would: in the environment its agents get, the
// repository's variables and its loaded .envrc, but with no agent
// credential, so wi commands it runs act as the person. Its output and
// errors go to out. It returns the command's exit status, -1 when a signal
// ended it, as when ctx ended.
func (a *App) RunCommand(ctx context.Context, opts ResolveOptions, command string, out io.Writer) (int, error) {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil {
		return 0, err
	}
	claim := m.Checkout.Claim
	if claim == nil {
		return 0, fmt.Errorf("item %s has no checkout to run a command in", m.ID)
	}
	env, _, warnings, err := a.agentRuntimeEnvironment(ctx, m, agent.ModeHeadless)
	if err != nil {
		return 0, err
	}
	for _, warning := range warnings {
		fmt.Fprintf(out, "warning: %s\n", warning)
	}
	slot, err := a.workspaceSlots().Slot(ctx, *claim)
	if err != nil {
		return 0, err
	}
	env["WI_ID"], env["WI_WORKTREE"] = m.ID, slot.Path()
	return slot.Exec(ctx, workspacecore.ExecRequest{Argv: []string{"/bin/sh", "-c", command}, Environment: exactRuntimeEnvironment(env), Stdout: out, Stderr: out})
}
