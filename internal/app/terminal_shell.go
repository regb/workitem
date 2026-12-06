package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/apperr"
)

type shellExitError int

func (e shellExitError) Error() string { return fmt.Sprintf("terminal shell exited with code %d", e) }
func (e shellExitError) ExitCode() int { return int(e) }

// ShellExec is a daemon-owned terminal child, not a client-side use case. Tmux
// supplies its effective default-shell and default-command for this pane.
func (a *App) ShellExec(ctx context.Context, itemID, claimID string, generation uint64, shell, command string) error {
	m, err := a.Store.LoadManifest(itemID)
	if err != nil {
		return err
	}
	claim := m.Checkout.Claim
	if claim == nil || claim.ID != claimID || claim.Generation != generation {
		return apperr.Stalef("terminal belongs to a superseded workspace claim")
	}
	if shell == "" {
		settings, ok := a.Tmux.(interface {
			ShellSettings(context.Context, string) (string, string, error)
		})
		if !ok {
			return fmt.Errorf("terminal shell settings adapter is not configured")
		}
		shell, command, err = settings.ShellSettings(ctx, os.Getenv("TMUX_PANE"))
		if err != nil {
			return err
		}
		if shell == "" {
			return fmt.Errorf("terminal default shell is required")
		}
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return err
	}
	if workspacecore.Enclosing(*claim) {
		// The user's shell and tmux's default command are host programs;
		// the slot runs its own login shell, in the checkout, with no
		// credential and no grant: a shell in the slot has no daemon access.
		code, err := slot.Exec(ctx, workspacecore.ExecRequest{
			Argv: []string{"/bin/sh", "-c", `exec "${SHELL:-/bin/sh}" -l`}, Environment: os.Environ(),
			Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, InheritProcessGroup: true,
		})
		if err != nil {
			return err
		}
		if code != 0 {
			return shellExitError(code)
		}
		return ctx.Err()
	}
	req := workspacecore.ExecRequest{
		Argv: []string{shell}, Argv0: "-" + filepath.Base(shell), Environment: os.Environ(),
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, InheritProcessGroup: true,
	}
	// Tmux may create a split in a checkout subdirectory. Preserve that
	// working directory while keeping execution relative to the slot root.
	if cwd, err := os.Getwd(); err == nil {
		root, rootErr := filepath.EvalSymlinks(slot.HostPath())
		physical, cwdErr := filepath.EvalSymlinks(cwd)
		if rootErr == nil && cwdErr == nil {
			if relative, err := filepath.Rel(root, physical); err == nil && filepath.IsLocal(relative) {
				req.Directory = relative
			}
		}
	}
	if command != "" {
		req.Argv = []string{shell, "-c", command}
		req.Argv0 = ""
	}
	code, err := slot.Exec(ctx, req)
	if err != nil {
		return err
	}
	if code != 0 {
		return shellExitError(code)
	}
	return ctx.Err()
}
