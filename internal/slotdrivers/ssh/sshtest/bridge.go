package sshtest

import (
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

// Bridge relays TCP connections from a port of this host to a target, and
// breaks them on demand, as a network does.
type Bridge struct {
	listener net.Listener
	target   string

	mu    sync.Mutex
	cond  *sync.Cond
	out   bool
	ended bool
	conns map[*net.TCPConn]bool
}

// NewBridge listens on a port of 127.0.0.1 and relays to target.
func NewBridge(target string) (*Bridge, error) { return ListenBridge("127.0.0.1:0", target) }

// ListenBridge is NewBridge on an address of its own.
func ListenBridge(address, target string) (*Bridge, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	b := &Bridge{listener: listener, target: target, conns: map[*net.TCPConn]bool{}}
	b.cond = sync.NewCond(&b.mu)
	go b.accept()
	return b, nil
}

// Port is the bridge's port on 127.0.0.1.
func (b *Bridge) Port() int { return b.listener.Addr().(*net.TCPAddr).Port }

// Kill resets every live connection. New ones are relayed.
func (b *Bridge) Kill() {
	b.mu.Lock()
	conns := b.conns
	b.conns = map[*net.TCPConn]bool{}
	b.mu.Unlock()
	for conn := range conns {
		reset(conn)
	}
}

// Outage stops relaying without closing anything: what either side sends is
// held, and a new connection is accepted but reaches nothing.
func (b *Bridge) Outage() { b.set(true) }

// Restore ends an outage: what was held is delivered.
func (b *Bridge) Restore() { b.set(false) }

func (b *Bridge) set(out bool) {
	b.mu.Lock()
	b.out = out
	b.mu.Unlock()
	b.cond.Broadcast()
}

// Close stops the bridge and resets its connections.
func (b *Bridge) Close() {
	b.mu.Lock()
	b.ended = true
	b.mu.Unlock()
	b.cond.Broadcast()
	_ = b.listener.Close()
	b.Kill()
}

// pass waits for an outage to end, and reports false once the bridge closed.
func (b *Bridge) pass() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.out && !b.ended {
		b.cond.Wait()
	}
	return !b.ended
}

func (b *Bridge) track(conn *net.TCPConn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended {
		return false
	}
	b.conns[conn] = true
	return true
}

func (b *Bridge) tracked(conn *net.TCPConn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conns[conn]
}

func (b *Bridge) accept() {
	for {
		conn, err := b.listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		go b.relay(conn.(*net.TCPConn))
	}
}

func (b *Bridge) relay(near *net.TCPConn) {
	if !b.track(near) {
		reset(near)
		return
	}
	if !b.pass() || !b.tracked(near) {
		reset(near)
		return
	}
	dialed, err := net.DialTimeout("tcp", b.target, 10*time.Second)
	if err != nil {
		reset(near)
		return
	}
	far := dialed.(*net.TCPConn)
	// A kill while dialing took near alone.
	if !b.track(far) || !b.tracked(near) {
		reset(near)
		reset(far)
		return
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); b.copy(far, near) }()
	go func() { defer wg.Done(); b.copy(near, far) }()
	wg.Wait()
	b.mu.Lock()
	delete(b.conns, near)
	delete(b.conns, far)
	b.mu.Unlock()
	_ = near.Close()
	_ = far.Close()
}

func (b *Bridge) copy(to, from *net.TCPConn) {
	buffer := make([]byte, 32<<10)
	for {
		n, err := from.Read(buffer)
		if !b.pass() {
			return
		}
		if n > 0 {
			if _, werr := to.Write(buffer[:n]); werr != nil {
				reset(from)
				return
			}
		}
		if errors.Is(err, io.EOF) {
			_ = to.CloseWrite()
			return
		}
		if err != nil {
			reset(to)
			return
		}
	}
}

// reset closes a connection with a TCP reset, as a dropped one ends.
func reset(conn *net.TCPConn) {
	_ = conn.SetLinger(0)
	_ = conn.Close()
}
