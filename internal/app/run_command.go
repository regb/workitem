package app

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/regb/workitem/internal/agent"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/leftovers"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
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
	// The command gets what the agent gets: the item's variables, secrets
	// included.
	if err := a.applyItemSecrets(ctx, m, env); err != nil {
		return 0, err
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return 0, err
	}
	checkout, err := a.slotCheckoutEnvironment(ctx, m, slot)
	if err != nil {
		fmt.Fprintf(out, "warning: %s\n", checkoutEnvironmentWarning(err))
	}
	maps.Copy(env, checkout)
	env["WI_ID"], env["WI_DIR"], env["WI_WORKTREE"] = m.ID, a.Store.ItemDir(m.ID), slot.Path()
	env[leftovers.Variable] = claim.ID
	delete(env, credential.FileVariable)
	if credentialFile != "" {
		env[credential.FileVariable] = credentialFile
	}
	if claim.Placement.Relayed() {
		explicit, err := a.explicitVariableNames(ctx, m)
		if err != nil {
			return 0, err
		}
		explicit = append(explicit, slices.Collect(maps.Keys(checkout))...)
		return a.runRelayedCommand(ctx, slot, claim.Placement, command, env, explicit, out, credentialFile)
	}
	req := workspacecore.ExecRequest{Argv: []string{"/bin/sh", "-c", command}, Environment: exactRuntimeEnvironment(env), Stdout: out, Stderr: out, StopProcessGroup: true}
	if workspacecore.Enclosing(*claim) {
		// The command reaches the daemon as the item, through its own
		// credential file and the public socket, and nothing else of wi's.
		if credentialFile != "" {
			req.Grants = append(req.Grants, slotprotocol.Grant{Path: credentialFile, Access: slotprotocol.GrantRead})
		}
		if a.APISocketPath != "" {
			req.Grants = append(req.Grants, slotprotocol.Grant{Path: a.APISocketPath, Access: slotprotocol.GrantConnect})
		}
		if req.Explicit, err = a.explicitVariableNames(ctx, m); err != nil {
			return 0, err
		}
		req.Explicit = append(req.Explicit, slices.Collect(maps.Keys(checkout))...)
	}
	return slot.Exec(ctx, req)
}
