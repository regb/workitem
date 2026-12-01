package app

import (
	"context"
	"fmt"
	"io"

	"github.com/regb/workitem/internal/agent"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/credential"
)

// RunCommand builds the agent environment afresh and runs shell code in
// the checkout. An empty credentialFile is the explicitly authorized host
// operator action; otherwise the command acts only as the item.
func (a *App) RunCommand(ctx context.Context, opts ResolveOptions, command string, out io.Writer, credentialFile string) (int, error) {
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
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return 0, err
	}
	env["WI_ID"], env["WI_DIR"], env["WI_WORKTREE"] = m.ID, a.Store.ItemDir(m.ID), slot.Path()
	delete(env, credential.FileVariable)
	if credentialFile != "" {
		env[credential.FileVariable] = credentialFile
	}
	return slot.Exec(ctx, workspacecore.ExecRequest{Argv: []string{"/bin/sh", "-c", command}, Environment: exactRuntimeEnvironment(env), Stdout: out, Stderr: out, StopProcessGroup: true})
}
