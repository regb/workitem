package slotagent

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/regb/workitem/internal/slotlink"
)

// ErrDetached reports something that needs the slot now, while the
// connection to it is down.
var ErrDetached = errors.New("the slot is out of reach; reconnecting")

// Connection states of a slot, as the host sees them.
const (
	// ConnectionUp: a connection carries the session.
	ConnectionUp = ""
	// ConnectionReconnecting: it was lost a moment ago.
	ConnectionReconnecting = "reconnecting"
	// ConnectionUnreachable: it has been down for a while. The host still
	// tries.
	ConnectionUnreachable = "unreachable"
)

const (
	// unreachableAfter is how long a slot is only reconnecting.
	unreachableAfter = 30 * time.Second
	firstBackoff     = 250 * time.Millisecond
	maxBackoff       = 15 * time.Second
	// attemptTimeout bounds one attempt to connect, a slot agent's start
	// included.
	attemptTimeout = 45 * time.Second
)

// StartOptions say how the host reaches a slot agent, and which.
type StartOptions struct {
	// Exec runs the slot agent's command with args in the slot, with env
	// added to its environment, over the slot's driver, until it exits.
	// Ending ctx stops it.
	Exec func(ctx context.Context, args, env []string, stdin io.Reader, stdout io.Writer) error
	// Dir is the slot agent's own directory in the slot.
	Dir string
	// OrphanTimeout is how long it works on without the host.
	OrphanTimeout time.Duration
	// Replace first ends the slot agents next to it, of hosts that died.
	Replace bool
	// OnConnection, when set, is told of each change of the connection's
	// state, and why. Calls do not overlap.
	OnConnection func(state string, why error)
	// Gone, when set, is asked after a failed attempt whether the slot
	// itself is gone or stopped, which ends the session.
	Gone func(context.Context) (reason string, gone bool)
}

// hostLink keeps a slot agent's session connected.
type hostLink struct {
	options StartOptions
	session string
	link    *slotlink.Link
	stopped chan struct{}
	// up is closed by the first connection.
	up     chan struct{}
	upOnce sync.Once

	stateMu sync.Mutex
	state   string
	timer   *time.Timer
	epoch   int
}

// Start starts a slot agent and connects to it. Whenever the connection is
// lost, it connects again, until the session ends: what the two sides say
// arrives once, however often that is.
func Start(ctx context.Context, options StartOptions) (*Client, error) {
	h := &hostLink{options: options, session: rand.Text(), stopped: make(chan struct{}), up: make(chan struct{})}
	h.link = slotlink.New(slotlink.Options{Session: h.session, Dialer: true, Handshake: attemptTimeout, OnState: h.changed})
	failed := make(chan error, 1)
	go h.keep(context.WithoutCancel(ctx), failed)
	select {
	case <-h.up:
	case err := <-failed:
		return nil, err
	case <-ctx.Done():
		_ = h.link.Close()
		return nil, ctx.Err()
	}
	return newClient(h.link, h.link, h.link, h), nil
}

// Attached reports whether the slot is in reach.
func (c *Client) Attached() bool { return c.link == nil || c.link.link.Attached() }

// WaitAttached waits until the slot is in reach, or the session ended.
func (c *Client) WaitAttached(ctx context.Context) error {
	if c.link == nil {
		return nil
	}
	return c.link.link.WaitAttached(ctx)
}

// Stopped is closed once the session ended and nothing of it runs on the
// host.
func (c *Client) Stopped() <-chan struct{} {
	if c.link == nil {
		return c.Done()
	}
	return c.link.stopped
}

func (h *hostLink) changed(lost error) {
	if lost == nil {
		h.upOnce.Do(func() { close(h.up) })
	}
	if h.link.Err() != nil {
		return
	}
	if lost == nil {
		h.set(ConnectionUp, nil)
		return
	}
	h.set(ConnectionReconnecting, lost)
}

func (h *hostLink) set(state string, why error) {
	h.stateMu.Lock()
	defer h.stateMu.Unlock()
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	h.epoch++
	if state == ConnectionReconnecting {
		epoch := h.epoch
		h.timer = time.AfterFunc(unreachableAfter, func() {
			h.stateMu.Lock()
			defer h.stateMu.Unlock()
			if h.epoch == epoch {
				h.tell(ConnectionUnreachable, why)
			}
		})
	}
	h.tell(state, why)
}

func (h *hostLink) tell(state string, why error) {
	// The first connection is no change.
	if state == h.state {
		return
	}
	h.state = state
	if h.options.OnConnection != nil {
		h.options.OnConnection(state, why)
	}
}

// keep connects, and connects again, until the link ends. A slot agent that
// never answered is not waited for: failed gets why.
func (h *hostLink) keep(ctx context.Context, failed chan<- error) {
	defer close(h.stopped)
	defer h.set(ConnectionUp, nil)
	attach := []string{"attach", "--dir", h.options.Dir}
	start := append(attach[:len(attach):len(attach)], "--start", "--orphan-timeout", h.options.OrphanTimeout.String())
	if h.options.Replace {
		start = append(start, "--replace")
	}
	if carried, err := h.connect(ctx, start, SessionVariable+"="+h.session); !carried {
		if err == nil {
			err = h.link.Err()
		}
		_ = h.link.Close()
		failed <- err
		return
	}
	backoff, attempts := firstBackoff, 0
	for {
		select {
		case <-h.link.Done():
			return
		case <-time.After(backoff):
		}
		carried, _ := h.connect(ctx, attach)
		if carried {
			// This is a new loss, or the end.
			backoff, attempts = firstBackoff, 0
			continue
		}
		attempts++
		backoff = min(backoff*2, maxBackoff)
		if h.options.Gone != nil && attempts >= 2 && h.link.Err() == nil {
			asked, cancel := context.WithTimeout(ctx, attemptTimeout)
			reason, gone := h.options.Gone(asked)
			cancel()
			if gone {
				h.link.Lose(reason)
			}
		}
	}
}

// connect carries the link over one exec until it breaks, or the link ends.
// It reports whether the exec carried it, and why it stopped.
func (h *hostLink) connect(ctx context.Context, args []string, env ...string) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	toAgent, stdin := io.Pipe()
	stdout, fromAgent := io.Pipe()
	exited := make(chan error, 1)
	go func() {
		err := h.options.Exec(ctx, args, env, toAgent, fromAgent)
		if err == nil {
			err = io.EOF
		}
		_ = fromAgent.CloseWithError(io.EOF)
		_ = toAgent.CloseWithError(io.ErrClosedPipe)
		exited <- err
	}()
	conn := &execConn{Reader: stdout, Writer: stdin, close: func() { _ = stdin.Close(); _ = stdout.Close() }}
	carried, lost := h.link.Attach(conn)
	if lost == nil {
		// Ended in agreement: the relay leaves by itself.
		select {
		case <-exited:
			cancel()
			return carried, nil
		case <-time.After(5 * time.Second):
		}
		cancel()
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
		}
		return carried, nil
	}
	// The exec may hang on a dead connection: it is stopped, not waited for.
	why := lost
	select {
	case err := <-exited:
		if !errors.Is(err, io.EOF) {
			why = fmt.Errorf("%w (%v)", err, lost)
		}
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	return carried, why
}

// execConn is an exec's stdio as a connection.
type execConn struct {
	io.Reader
	io.Writer
	once  sync.Once
	close func()
}

func (c *execConn) Close() error {
	c.once.Do(c.close)
	return nil
}
