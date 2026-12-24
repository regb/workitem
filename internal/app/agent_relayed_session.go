package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/slotagent"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// The runtime host and the slot agent talk over an exec of the slot's
// driver, which a network may take away at any time. The slot agent
// outlives it, and the host runs another: see internal/slotagent. What the
// host does meanwhile is here.

const (
	// commandOrphanTimeout bounds how long a command run in a slot goes on
	// without the host that waits for it.
	commandOrphanTimeout = 10 * time.Minute
	// settleTimeout bounds how long an event waits for the conversation it
	// follows while the slot is in reach.
	settleTimeout = 10 * time.Second
	// stopReconnectWait is how long a runtime told to stop waits for a slot
	// out of reach, to stop the agent there.
	stopReconnectWait = 3 * time.Second
)

// slotAgentOptions reach a slot agent of dir through the slot's exec.
func slotAgentOptions(slot slotExec, binary, dir string) slotagent.StartOptions {
	return slotagent.StartOptions{
		Dir: dir,
		Exec: func(ctx context.Context, args, env []string, stdin io.Reader, stdout io.Writer) error {
			stderr := &lockedTail{limit: 4096}
			// Coming back to a slot agent, which knows its session, is no new
			// use of the slot.
			joins := !slices.Contains(args, "--start")
			code, err := slot.Exec(ctx, workspacecore.ExecRequest{Joins: joins, Argv: append([]string{binary, slotagent.Command}, args...), Environment: env, Stdin: stdin, Stdout: stdout, Stderr: stderr})
			if err == nil && code != 0 {
				err = fmt.Errorf("slot agent exited with code %d: %s", code, stderr)
			}
			return err
		},
		Gone: func(ctx context.Context) (string, bool) {
			stater, ok := slot.(interface {
				SlotState(context.Context) (slotprotocol.Status, error)
			})
			if !ok {
				return "", false
			}
			state, err := stater.SlotState(ctx)
			if err != nil {
				return "", false
			}
			switch state.State {
			case slotprotocol.StateMissing:
				if state.Message != "" {
					return "the slot is gone: " + state.Message, true
				}
				return "the slot is gone", true
			case slotprotocol.StateStopped:
				return "the slot was stopped", true
			}
			return "", false
		},
	}
}

// lockedTail keeps the last limit bytes written to it.
type lockedTail struct {
	limit  int
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (w *lockedTail) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buffer.Write(p)
	if extra := w.buffer.Len() - w.limit; extra > 0 {
		w.buffer.Next(extra)
	}
	return len(p), nil
}

func (w *lockedTail) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(w.buffer.String())
}

// endSlotAgent ends a slot agent's session, which stops what it runs and
// removes its files. One that cannot be told, its slot out of reach, does so
// by itself at its orphan timeout.
func endSlotAgent(client *slotagent.Client) {
	if !client.Attached() {
		wait, cancel := context.WithTimeout(context.Background(), stopReconnectWait)
		_ = client.WaitAttached(wait)
		cancel()
	}
	_ = client.Close()
	select {
	case <-client.Stopped():
	case <-time.After(10 * time.Second):
	}
}

// untilSignalled ends the returned context when the process is told to end:
// what runs in a slot outlives this process unless it is stopped.
func untilSignalled(ctx context.Context) (context.Context, func()) {
	return signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGHUP, os.Interrupt)
}

// connectionRecord keeps the runtime's record of its connection current:
// what status shows while the slot is out of reach.
type connectionRecord struct {
	app             *App
	item, runtimeID string
	log             io.Writer

	mu     sync.Mutex
	state  string
	lostAt time.Time
	lost   chan struct{}
	wake   chan struct{}
	done   chan struct{}
	ended  chan struct{}
}

func (a *App) recordConnection(item, runtimeID string, log io.Writer) *connectionRecord {
	c := &connectionRecord{app: a, item: item, runtimeID: runtimeID, log: log, lost: make(chan struct{}), wake: make(chan struct{}, 1), done: make(chan struct{}), ended: make(chan struct{})}
	go c.keep()
	return c
}

// changed is told of the connection's state by the slot agent's client.
func (c *connectionRecord) changed(state string, why error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if state != slotagent.ConnectionUp && c.state == slotagent.ConnectionUp {
		c.lostAt = c.app.now()
		close(c.lost)
	}
	if state == slotagent.ConnectionUp && c.state != slotagent.ConnectionUp {
		c.lost = make(chan struct{})
	}
	c.state = state
	switch state {
	case slotagent.ConnectionUp:
		fmt.Fprintln(c.log, "relayed agent: reconnected to the slot")
	default:
		fmt.Fprintf(c.log, "relayed agent: the slot is %s: %v\n", state, why)
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// losing is closed once the connection the slot has now is lost.
func (c *connectionRecord) losing() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lost
}

func (c *connectionRecord) keep() {
	defer close(c.ended)
	saved := slotagent.ConnectionUp
	for {
		select {
		case <-c.done:
			return
		case <-c.wake:
		}
		for {
			c.mu.Lock()
			state, lostAt := c.state, c.lostAt
			c.mu.Unlock()
			change := coordinator.RuntimeSemanticEvent{ID: "connection-" + rand.Text(), RuntimeID: c.runtimeID, WorkItemID: c.item, Type: coordinator.EventRuntimeConnection, Timestamp: c.app.now().UTC()}
			if state != slotagent.ConnectionUp {
				change.Connection, change.ConnectionLostAt = state, &lostAt
			}
			if state == saved || c.save(change) == nil {
				saved = state
				break
			}
			// The daemon may be restarting.
			select {
			case <-c.done:
				return
			case <-time.After(time.Second):
			}
		}
	}
}

// save tells the daemon, which may be of another build than this process: it
// takes nothing but events from those.
func (c *connectionRecord) save(change coordinator.RuntimeSemanticEvent) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := c.app.coordinatorClient().IngestRuntimeEvent(ctx, change)
	var retry *driverprotocol.EventRejectedError
	if err := runtimeRelayError(err); err != nil && !errors.As(err, &retry) {
		fmt.Fprintf(c.log, "relayed agent: the daemon does not record the connection: %v\n", err)
		return nil
	}
	return err
}

func (c *connectionRecord) close() {
	close(c.done)
	<-c.ended
}

// submitEvent hands an event the slot agent kept to the host's event
// socket. The driver was already answered, so an event the host cannot take
// now is tried again; only a refusal for good is returned.
func (c *connectionRecord) submitEvent(ctx context.Context, socket string, event driverprotocol.RuntimeEvent) error {
	for wait := 50 * time.Millisecond; ; wait = min(wait*2, 5*time.Second) {
		submit, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := driverprotocol.SubmitEvent(submit, socket, event)
		cancel()
		if err == nil {
			return nil
		}
		var rejected *driverprotocol.EventRejectedError
		if errors.As(err, &rejected) && !rejected.Retryable {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// settle flushes a mirror before an event that follows what it copies. The
// time the slot is out of reach does not count.
func settle(ctx context.Context, client *slotagent.Client, mirror *slotagent.Mirror) {
	for attempt := 0; attempt < 5 && ctx.Err() == nil && mirror.Err() == nil; attempt++ {
		if client.WaitAttached(ctx) != nil {
			return
		}
		flush, cancel := context.WithTimeout(ctx, settleTimeout)
		err := mirror.Flush(flush)
		cancel()
		if err == nil || client.Attached() {
			return
		}
	}
}

// collectConversation brings back what an agent wrote in the slot and the
// host never got: its slot agent died, or its runtime host did.
func collectConversation(ctx context.Context, slot slotExec, binary, root, conversation, hostDir string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	options := slotAgentOptions(slot, binary, path.Join(root, "c", shortID()))
	options.OrphanTimeout = time.Minute
	client, err := slotagent.Start(ctx, options)
	if err != nil {
		return err
	}
	defer endSlotAgent(client)
	return client.Collect(ctx, conversation, hostDir)
}
