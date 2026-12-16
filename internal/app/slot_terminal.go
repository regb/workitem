package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/credential"
)

// SlotTerminal is a login shell in an item's checkout, in a pseudo-terminal
// the daemon holds for an API client: a terminal exec of the slot's driver
// (in a slot that encloses its processes, inside it; on the host, the
// user's own shell), whose input, output and size the client drives.
type SlotTerminal struct {
	master    *os.File
	cancel    context.CancelFunc
	done      chan struct{}
	closeOnce sync.Once
	code      int
	err       error
}

// OpenSlotTerminal starts a login shell in the checkout of an item whose
// slot encloses its processes. The shell has no daemon access: no
// credential, no grant. A slot on the host is refused: a host shell would
// be the user's own terminal, with their powers.
func (a *App) OpenSlotTerminal(ctx context.Context, itemID string, rows, columns uint16) (*SlotTerminal, error) {
	m, err := a.ResolveItem(ctx, ResolveOptions{Selector: itemID})
	if err != nil {
		return nil, err
	}
	claim := m.Checkout.Claim
	if claim == nil {
		return nil, fmt.Errorf("item %s has no checkout to open a terminal in", m.ID)
	}
	enclosed := workspacecore.Enclosing(*claim)
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return nil, err
	}
	// A shell gets what the agent gets: the item's variables, secrets
	// included, since anything in the slot can read the agent's anyway.
	vars, err := a.resolveItemVariables(ctx, m)
	if err != nil {
		return nil, err
	}
	values, err := a.secretValues(vars)
	if err != nil {
		return nil, err
	}
	maps.Copy(values, vars.Values)
	master, tty, err := pty.Open()
	if err != nil {
		return nil, fmt.Errorf("open a pseudo-terminal: %w", err)
	}
	if rows == 0 || columns == 0 {
		rows, columns = 24, 80
	}
	_ = pty.Setsize(master, &pty.Winsize{Rows: rows, Cols: columns})
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	t := &SlotTerminal{master: master, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(t.done)
		req := workspacecore.ExecRequest{
			Argv:        []string{"/bin/sh", "-c", `exec "${SHELL:-/bin/sh}" -l`},
			Environment: withVariables([]string{"TERM=xterm-256color", "COLORTERM=truecolor"}, values),
			Explicit:    vars.Names(),
			Stdin:       tty, Stdout: tty, Stderr: tty,
			// The shell takes the terminal: the driver allocates one in the
			// slot and relays it.
			InheritProcessGroup: true,
		}
		if !enclosed {
			// On the host, the shell is the user's own, in the checkout:
			// their environment as the daemon has it, without wi's, and
			// leading a session on this terminal.
			req.Environment = withVariables(hostTerminalEnvironment(os.Environ()), values)
			req.Session = true
		}
		t.code, t.err = slot.Exec(run, req)
		// The shell gone, its output ends once read.
		_ = tty.Close()
	}()
	return t, nil
}

// Read reads the terminal's output. It fails once the shell has ended and
// its output was read, or the terminal was closed.
func (t *SlotTerminal) Read(p []byte) (int, error) { return t.master.Read(p) }

// Write types into the terminal.
func (t *SlotTerminal) Write(p []byte) (int, error) { return t.master.Write(p) }

// Resize changes the terminal's size, which the shell hears of.
func (t *SlotTerminal) Resize(rows, columns uint16) error {
	if rows == 0 || columns == 0 {
		return apperr.Invalidf("a terminal needs rows and columns")
	}
	return pty.Setsize(t.master, &pty.Winsize{Rows: rows, Cols: columns})
}

// Done is closed once the shell has ended.
func (t *SlotTerminal) Done() <-chan struct{} { return t.done }

// Wait returns the shell's exit status once it has ended.
func (t *SlotTerminal) Wait() (int, error) {
	<-t.done
	return t.code, t.err
}

// Close ends the shell, waiting a bounded time for it, and the terminal.
func (t *SlotTerminal) Close() error {
	t.closeOnce.Do(func() {
		t.cancel()
		select {
		case <-t.done:
		case <-time.After(15 * time.Second):
			t.err = errors.Join(t.err, fmt.Errorf("the shell did not end"))
		}
		_ = t.master.Close()
	})
	return nil
}

// hostTerminalEnvironment is a host shell's environment: the daemon's,
// which is its user's, without wi's own variables (the daemon's socket and
// credentials, an item's identity) or tmux's, and with a colour terminal.
func hostTerminalEnvironment(daemon []string) []string {
	out := make([]string, 0, len(daemon)+2)
	for _, entry := range daemon {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "WI_") || name == "TMUX" || name == "TMUX_PANE" || name == "TERM" || name == "COLORTERM" || name == credential.FileVariable {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "TERM=xterm-256color", "COLORTERM=truecolor")
}
