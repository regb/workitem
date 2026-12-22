package app

import (
	"context"
	"fmt"
	"os"
	"path"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/slotagent"
)

const (
	// attachSettled is how long an attached terminal lived for its end to
	// be no failure to attach.
	attachSettled = 5 * time.Second
	// maxAttachFailures bounds failures to attach in a row, with the slot
	// in reach.
	maxAttachFailures = 20
)

// execRelayedTUI runs a TUI agent's driver in a private tmux in the slot.
// The slot agent runs its server, which lives on without the host; a
// terminal exec of the slot's driver attaches its client to the user's
// terminal, the runtime host's, a pane of the user's tmux, and is run again
// when the connection it took is lost. The driver's sockets still cross
// through the slot agent.
func (a *App) execRelayedTUI(ctx context.Context, slot workspacecore.Slot, client *slotagent.Client, connection *connectionRecord, r relayedRuntime, argv []string, env map[string]string) error {
	size := []string{"-d"}
	if window, err := unix.IoctlGetWinsize(int(os.Stdin.Fd()), unix.TIOCGWINSZ); err == nil && window.Col > 0 && window.Row > 0 {
		size = append(size, "-x", strconv.Itoa(int(window.Col)), "-y", strconv.Itoa(int(window.Row)))
	}
	socket := path.Join(r.base, "tmux.sock")
	tmux, command := privateTmux(socket, argv, size...)
	// The server leaves the slot agent's process group: this waits for its
	// end, and Finally ends it, whatever ends the wait.
	wait := `socket=$1; shift; "$@" || exit; tmux -S "$socket" wait-for agent-ended >/dev/null 2>&1; exit 0`
	type result struct {
		code int
		err  error
	}
	ended := make(chan result, 1)
	serverCtx, stopServer := context.WithCancel(ctx)
	defer stopServer()
	said := &lockedTail{limit: 4096}
	go func() {
		code, err := client.Exec(serverCtx, slotagent.ExecRequest{
			Argv: append([]string{"/bin/sh", "-c", wait, "sh", socket}, command...),
			Env:  env, Dir: slot.Path(), PathPrepend: []string{path.Dir(r.binary)}, DropOutput: true,
			Finally: append(append([]string(nil), tmux...), "kill-server"),
		}, nil, said, said)
		ended <- result{code, err}
	}()
	finish := func(end result) error {
		if end.err != nil {
			return relayedError(client, end.err)
		}
		if end.code != 0 {
			return fmt.Errorf("agent tmux exited with code %d: %s", end.code, said)
		}
		return ctx.Err()
	}
	// attach-session would itself start a server that is not up yet, or no
	// longer, without the agent's environment: only has-session does not.
	attach := []string{"/bin/sh", "-c", `tmux -S "$1" has-session -t agent 2>/dev/null || exit 75; exec tmux -S "$1" -f /dev/null attach-session -t agent`, "sh", socket}
	var terminal []string
	var names []string
	for _, name := range []string{"TERM", "COLORTERM"} {
		if value, ok := env[name]; ok {
			terminal, names = append(terminal, name+"="+value), append(names, name)
		}
	}
	failures := 0
	for {
		lost := connection.losing()
		if !client.Attached() {
			fmt.Fprint(os.Stdout, "\r\n[wi: the agent's slot is out of reach; reconnecting]\r\n")
			reached := make(chan struct{})
			waitCtx, cancel := context.WithCancel(ctx)
			go func() { defer close(reached); _ = client.WaitAttached(waitCtx) }()
			select {
			case end := <-ended:
				cancel()
				return finish(end)
			case <-reached:
				cancel()
			}
			if ctx.Err() != nil {
				return finish(<-ended)
			}
			lost = connection.losing()
		}
		attachCtx, stopAttach := context.WithCancel(ctx)
		attached := make(chan result, 1)
		started := time.Now()
		var stderr lockedTail
		stderr.limit = 1024
		go func() {
			code, err := slot.Exec(attachCtx, workspacecore.ExecRequest{
				Joins: true,
				Argv:  attach, Environment: terminal, Explicit: names,
				Stdin: os.Stdin, Stdout: os.Stdout, Stderr: &stderr,
				// The process keeps the runtime host's terminal: the driver
				// allocates one in the slot and relays it.
				InheritProcessGroup: true,
				Terminals:           true,
			})
			attached <- result{code, err}
		}()
		select {
		case end := <-ended:
			stopAttach()
			<-attached
			return finish(end)
		case <-lost:
			// Its connection may hang rather than end.
			stopAttach()
			<-attached
			continue
		case end := <-attached:
			stopAttach()
			// The session's end ends its client first.
			if done, ok := continueAfter(ctx, ended, 300*time.Millisecond); ok {
				return finish(done)
			}
			if ctx.Err() != nil {
				return finish(<-ended)
			}
			if _, err := unix.IoctlGetWinsize(int(os.Stdin.Fd()), unix.TIOCGWINSZ); err != nil {
				return fmt.Errorf("the agent's terminal is gone: %w", err)
			}
			if time.Since(started) > attachSettled {
				failures = 0
				continue
			}
			if failures++; failures >= maxAttachFailures {
				return fmt.Errorf("attach to the agent's terminal in the slot: exit %d: %v: %s", end.code, end.err, &stderr)
			}
		}
	}
}

// continueAfter waits, unless ended has something first.
func continueAfter[T any](ctx context.Context, ended <-chan T, wait time.Duration) (T, bool) {
	var none T
	select {
	case end := <-ended:
		return end, true
	case <-ctx.Done():
	case <-time.After(wait):
	}
	return none, false
}
