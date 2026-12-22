package slotlink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// pair is the two sides of a link and a network between them.
type pair struct {
	host, slot *Link
	mu         sync.Mutex
	conns      []net.Conn
}

func newPair(t *testing.T, options Options) *pair {
	t.Helper()
	options.Session = "s"
	slot := options
	slot.OnState = nil
	options.Dialer = true
	p := &pair{host: New(options), slot: New(slot)}
	t.Cleanup(func() { _ = p.host.Close(); _ = p.slot.Close(); p.kill() })
	return p
}

// connect carries the link over a new connection, and returns how it ends.
func (p *pair) connect(wrap func(net.Conn) net.Conn) <-chan error {
	a, b := net.Pipe()
	if wrap != nil {
		a = wrap(a)
	}
	p.mu.Lock()
	p.conns = append(p.conns, a, b)
	p.mu.Unlock()
	go func() { _, _ = p.slot.Attach(b) }()
	ended := make(chan error, 1)
	go func() { _, err := p.host.Attach(a); ended <- err }()
	return ended
}

func (p *pair) kill() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.conns {
		_ = conn.Close()
	}
	p.conns = nil
}

// brittle breaks after it wrote so many bytes, in the middle of a packet.
type brittle struct {
	net.Conn
	mu   sync.Mutex
	left int
}

func (b *brittle) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) > b.left {
		n, _ := b.Conn.Write(p[:b.left])
		_ = b.Conn.Close()
		return n, io.ErrClosedPipe
	}
	b.left -= len(p)
	return b.Conn.Write(p)
}

// Both directions carry megabytes over connections that keep breaking
// anywhere, and each byte arrives once.
func TestNothingIsLostOrRepeated(t *testing.T) {
	p := newPair(t, Options{Ping: 20 * time.Millisecond, Silence: 5 * time.Second})
	random := rand.New(rand.NewPCG(1, 2))
	stop := make(chan struct{})
	reconnected := 0
	var reconnecting sync.WaitGroup
	reconnecting.Add(1)
	go func() {
		defer reconnecting.Done()
		for {
			ended := p.connect(func(conn net.Conn) net.Conn { return &brittle{Conn: conn, left: 200 + random.IntN(700<<10)} })
			select {
			case <-ended:
				reconnected++
			case <-stop:
				return
			}
		}
	}()
	var wg sync.WaitGroup
	carry := func(from io.Writer, to io.Reader, seed uint64) {
		data := make([]byte, 12<<20)
		source := rand.New(rand.NewPCG(seed, 9))
		for i := range data {
			data[i] = byte(source.Uint32())
		}
		wg.Add(2)
		go func() {
			defer wg.Done()
			for rest := data; len(rest) > 0; {
				n := min(len(rest), 1+source.IntN(90<<10))
				if _, err := from.Write(rest[:n]); err != nil {
					t.Error(err)
					return
				}
				rest = rest[n:]
			}
		}()
		go func() {
			defer wg.Done()
			got := make([]byte, len(data))
			if _, err := io.ReadFull(to, got); err != nil || sha256.Sum256(got) != sha256.Sum256(data) {
				t.Errorf("received other bytes (%v)", err)
			}
		}()
	}
	carry(p.host, p.slot, 3)
	carry(p.slot, p.host, 4)
	wg.Wait()
	close(stop)
	reconnecting.Wait()
	if reconnected < 5 {
		t.Fatalf("only %d connections broke", reconnected)
	}
}

func TestWritesWaitForAConnection(t *testing.T) {
	p := newPair(t, Options{})
	if _, err := p.slot.Write([]byte("held")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := p.host.WaitAttached(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("attached without a connection: %v", err)
	}
	p.connect(nil)
	if err := p.host.WaitAttached(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(p.host, got); err != nil || string(got) != "held" {
		t.Fatalf("%q, %v", got, err)
	}
}

// stalled carries nothing once stalled, and closes nothing.
type stalled struct {
	net.Conn
	stop chan struct{}
}

func (s stalled) Write(p []byte) (int, error) {
	select {
	case <-s.stop:
		return len(p), nil
	default:
		return s.Conn.Write(p)
	}
}

func TestASilentConnectionIsGivenUp(t *testing.T) {
	states := make(chan error, 8)
	p := newPair(t, Options{Ping: 10 * time.Millisecond, Silence: 80 * time.Millisecond, OnState: func(lost error) { states <- lost }})
	stop := make(chan struct{})
	a, b := net.Pipe()
	go func() { _, _ = p.slot.Attach(stalled{b, stop}) }()
	ended := make(chan error, 1)
	go func() { _, err := p.host.Attach(a); ended <- err }()
	if err := <-states; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		t.Fatalf("a quiet connection was given up: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(stop)
	if err := <-ended; err == nil || !strings.Contains(err.Error(), "no sign") {
		t.Fatalf("a silent connection ended with %v", err)
	}
	if err := <-states; err == nil {
		t.Fatal("the loss was not told")
	}
}

func TestEnding(t *testing.T) {
	p := newPair(t, Options{})
	ended := p.connect(nil)
	if err := p.slot.WaitAttached(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.slot.Write([]byte("last words")); err != nil {
		t.Fatal(err)
	}
	_ = p.slot.End("the machine stops")
	got, err := io.ReadAll(p.host)
	if err != nil || string(got) != "last words" {
		t.Fatalf("%q, %v", got, err)
	}
	var gone *GoneError
	if <-p.host.Done(); !errors.As(p.host.Err(), &gone) || gone.Reason != "the machine stops" {
		t.Fatalf("ended with %v", p.host.Err())
	}
	if err := <-ended; err != nil {
		t.Fatalf("the connection of an ended link: %v", err)
	}
	if _, err := p.host.Write([]byte("x")); err == nil {
		t.Fatal("wrote to an ended link")
	}

	// A closed link with no connection ends at once.
	alone := New(Options{Session: "s"})
	_ = alone.Close()
	<-alone.Done()
}

func TestNewestConnectionTakesOver(t *testing.T) {
	p := newPair(t, Options{})
	first := p.connect(nil)
	if err := p.host.WaitAttached(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := p.connect(nil)
	if err := <-first; err == nil {
		t.Fatal("the first connection stayed")
	}
	if _, err := p.host.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 2)
	if _, err := io.ReadFull(p.slot, got); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-second:
		t.Fatalf("the second connection ended: %v", err)
	default:
	}
}

func TestRefusals(t *testing.T) {
	attach := func(answer func(io.ReadWriter)) (error, *Link) {
		l := New(Options{Session: "s", Dialer: true, Handshake: 100 * time.Millisecond})
		a, b := net.Pipe()
		go func() {
			_, _, _ = readPacket(b)
			answer(b)
		}()
		_, err := l.Attach(a)
		return err, l
	}
	var gone *GoneError
	err, l := attach(func(w io.ReadWriter) { _ = Refuse(w, "rebooted") })
	if !errors.As(err, &gone) || gone.Reason != "rebooted" || l.Err() == nil {
		t.Fatalf("a gone agent: %v, %v", err, l.Err())
	}
	for name, h := range map[string]hello{"session": {Version: version, Session: "other"}, "version": {Version: 9, Session: "s"}, "offset": {Version: version, Session: "s", Received: 7}} {
		if err, l := attach(func(w io.ReadWriter) { _ = writePacket(w, packetHello, encode(h)) }); err == nil || l.Attached() || l.Err() != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err, _ := attach(func(w io.ReadWriter) {}); err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("no answer: %v", err)
	}
	for _, packet := range [][]byte{{packetData, 0xff, 0, 0, 0}, {packetAck, 0, 0, 0, 1, 1}, {9, 0, 0, 0, 0}} {
		if _, _, err := readPacket(bytes.NewReader(packet)); err == nil {
			t.Errorf("accepted %v", packet)
		}
	}
}
