// Package slotlink is a reliable byte stream over successive connections:
// what the host and a slot agent say to each other survives the connection
// that carries it. Each side keeps what it sent until the other has it. When
// a connection breaks, or carries nothing for too long, another takes over
// where it ended: nothing is lost, and nothing arrives twice.
//
// A packet is a 5-byte header (type, payload length) and its payload. The
// host starts a connection with a hello naming the session and how many
// bytes it has received; the slot agent answers with its own.
package slotlink

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

const (
	packetHello byte = 1
	// packetData carries an 8-byte offset, then the stream's bytes from it.
	packetData byte = 2
	// packetAck carries the 8-byte offset up to which its sender received.
	// Sent every Ping whatever changed, it is also the sign of life.
	packetAck byte = 3
	// packetEnd ends the stream for good; its payload is an ending.
	packetEnd byte = 4

	headerSize = 5
	maxData    = 32 << 10
	maxControl = 8 << 10
	// maxUnacked is how much a side keeps for the other: a writer waits
	// beyond it, as while the connection is down for long.
	maxUnacked = 8 << 20
	// maxUnread bounds what was received and not yet read.
	maxUnread = 1 << 20
	// ackEvery is how many received bytes are acknowledged at once.
	ackEvery = 64 << 10

	version = 1
)

// Defaults of Options.
const (
	DefaultPing      = 5 * time.Second
	DefaultSilence   = 20 * time.Second
	DefaultHandshake = 20 * time.Second
	// closeWait bounds how long Close waits to send what is left.
	closeWait = 2 * time.Second
)

// Options configure a link.
type Options struct {
	// Session names the link; both sides give the same.
	Session string
	// Dialer is the side that starts connections: the host.
	Dialer bool
	// Ping is how often a side shows it is alive, Silence how long a
	// connection may carry nothing before it is given up, and Handshake how
	// long one may take to start.
	Ping, Silence, Handshake time.Duration
	// OnState, when set, is told each time a connection takes over (nil) or
	// is lost (why). Calls do not overlap.
	OnState func(lost error)
}

// GoneError reports a link that cannot be resumed: its other side ended.
type GoneError struct{ Reason string }

func (e *GoneError) Error() string {
	if e.Reason == "" {
		return "the slot agent ended"
	}
	return "the slot agent ended: " + e.Reason
}

// ErrClosed reports use of a link this side closed.
var ErrClosed = errors.New("slot link closed")

type hello struct {
	Version  int    `json:"version"`
	Session  string `json:"session"`
	Received int64  `json:"received"`
}

type ending struct {
	Reason string `json:"reason,omitempty"`
}

// Link is one side of a resumable stream. Its Read and Write are for one
// reader and one writer at a time, like a connection's.
type Link struct {
	options Options

	stateMu sync.Mutex // serializes OnState

	mu   sync.Mutex
	cond *sync.Cond
	// out holds the bytes from offset acked to written.
	out            []byte
	acked, written int64
	in             []byte
	received       int64
	carrier        *carrier
	// closing is set once this side ends the stream, for reason.
	closing bool
	reason  string
	err     error
	done    chan struct{}
}

// carrier is one connection carrying the link.
type carrier struct {
	conn    io.ReadWriteCloser
	sent    int64 // offset up to which it was given bytes
	ackSent int64
	ackDue  bool
	// heard is when it last carried something; reading is unset while its
	// reader waits for this side, which is no silence of the other's.
	heard   time.Time
	waiting bool
	lost    error
	stopped chan struct{} // its reader ended: it changes received no more
}

// New makes a link with no connection yet: Attach gives it one.
func New(options Options) *Link {
	if options.Ping <= 0 {
		options.Ping = DefaultPing
	}
	if options.Silence <= 0 {
		options.Silence = DefaultSilence
	}
	if options.Handshake <= 0 {
		options.Handshake = DefaultHandshake
	}
	l := &Link{options: options, done: make(chan struct{})}
	l.cond = sync.NewCond(&l.mu)
	return l
}

// Done is closed once the link ended for good; Err then says why: io.EOF
// when the other side ended it without a reason.
func (l *Link) Done() <-chan struct{} { return l.done }

func (l *Link) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// Attached reports whether a connection carries the link now.
func (l *Link) Attached() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.carrier != nil
}

// WaitAttached waits until a connection carries the link.
func (l *Link) WaitAttached(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.cond.Broadcast()
	})
	defer stop()
	l.mu.Lock()
	defer l.mu.Unlock()
	for l.carrier == nil && l.err == nil && ctx.Err() == nil {
		l.cond.Wait()
	}
	if l.err != nil {
		return l.err
	}
	return ctx.Err()
}

func (l *Link) Read(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.in) == 0 && l.err == nil {
		l.cond.Wait()
	}
	if len(l.in) == 0 {
		var gone *GoneError
		if errors.As(l.err, &gone) {
			return 0, io.EOF
		}
		return 0, l.err
	}
	n := copy(p, l.in)
	l.in = l.in[n:]
	if len(l.in) == 0 {
		l.in = nil
	}
	l.cond.Broadcast()
	return n, nil
}

// Write queues p for the other side. It waits while too much is queued,
// however long the connection is down.
func (l *Link) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for len(p) > 0 {
		for len(l.out) >= maxUnacked && l.err == nil && !l.closing {
			l.cond.Wait()
		}
		if l.err != nil {
			return total, l.err
		}
		if l.closing {
			return total, ErrClosed
		}
		n := min(len(p), maxUnacked-len(l.out))
		l.out = append(l.out, p[:n]...)
		l.written += int64(n)
		total += n
		p = p[n:]
		l.cond.Broadcast()
	}
	return total, nil
}

// Close ends the link for both sides, once what was written is sent: at
// once when no connection carries it.
func (l *Link) Close() error { return l.End("") }

// End is Close with a reason, which the other side gets.
func (l *Link) End(reason string) error {
	l.mu.Lock()
	if l.err != nil {
		l.mu.Unlock()
		return nil
	}
	if !l.closing {
		l.closing, l.reason = true, reason
		if l.carrier == nil {
			l.failLocked(ErrClosed)
		} else {
			time.AfterFunc(closeWait, func() { l.fail(ErrClosed) })
		}
	}
	l.cond.Broadcast()
	l.mu.Unlock()
	return nil
}

// Lose ends the link on this side alone: the other is known to be gone.
func (l *Link) Lose(reason string) { l.fail(&GoneError{Reason: reason}) }

func (l *Link) fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failLocked(err)
}

func (l *Link) failLocked(err error) {
	if l.err != nil {
		return
	}
	l.err = err
	l.out = nil
	if l.carrier != nil {
		l.loseLocked(l.carrier, err)
	}
	close(l.done)
	l.cond.Broadcast()
}

// loseLocked ends a connection, for the reason first given.
func (l *Link) loseLocked(c *carrier, err error) {
	if c.lost == nil {
		c.lost = err
		// Closing may wait for a write under way.
		go c.conn.Close()
	}
	l.cond.Broadcast()
}

// Attach has conn carry the link until it breaks, and returns whether it
// did, and why it stopped; a nil error once the link ended. A connection that
// takes over ends the one before it.
func (l *Link) Attach(conn io.ReadWriteCloser) (carried bool, err error) {
	reader := bufio.NewReaderSize(conn, 64<<10)
	timedOut := false
	var timeMu sync.Mutex
	timer := time.AfterFunc(l.options.Handshake, func() {
		timeMu.Lock()
		timedOut = true
		timeMu.Unlock()
		_ = conn.Close()
	})
	refuse := func(err error) (bool, error) {
		timer.Stop()
		_ = conn.Close()
		timeMu.Lock()
		defer timeMu.Unlock()
		if timedOut {
			return false, fmt.Errorf("no answer within %s", l.options.Handshake)
		}
		return false, err
	}
	var peer hello
	if !l.options.Dialer {
		var err error
		if peer, err = readHello(reader); err != nil {
			return refuse(err)
		}
		if peer.Session != l.options.Session {
			_ = writePacket(conn, packetEnd, encode(ending{Reason: "another session holds the slot agent"}))
			return refuse(errors.New("a connection of another session"))
		}
	}
	// The one before must stop receiving before this side says what it has.
	l.mu.Lock()
	for l.carrier != nil {
		previous := l.carrier
		l.loseLocked(previous, errors.New("another connection took over"))
		l.mu.Unlock()
		<-previous.stopped
		l.mu.Lock()
		for l.carrier == previous {
			l.cond.Wait()
		}
	}
	if l.err != nil {
		err, reason := l.err, l.reason
		l.mu.Unlock()
		if !l.options.Dialer {
			_ = Refuse(conn, reason)
		}
		_, _ = refuse(err)
		return false, nil
	}
	received := l.received
	l.mu.Unlock()
	if err := writePacket(conn, packetHello, encode(hello{Version: version, Session: l.options.Session, Received: received})); err != nil {
		return refuse(err)
	}
	if l.options.Dialer {
		var err error
		if peer, err = readHello(reader); err != nil {
			var gone *GoneError
			if errors.As(err, &gone) {
				l.fail(gone)
			}
			return refuse(err)
		}
		if peer.Session != l.options.Session {
			return refuse(errors.New("the slot agent answered for another session"))
		}
	}
	c := &carrier{conn: conn, sent: peer.Received, ackSent: received, heard: time.Now(), stopped: make(chan struct{})}
	l.mu.Lock()
	if l.err != nil || l.carrier != nil {
		l.mu.Unlock()
		return refuse(errors.New("the link changed while connecting"))
	}
	if err := l.ackLocked(peer.Received); err != nil {
		l.mu.Unlock()
		return refuse(err)
	}
	if !timer.Stop() {
		l.mu.Unlock()
		return refuse(errors.New("the connection took too long to start"))
	}
	l.carrier = c
	l.mu.Unlock()
	l.cond.Broadcast()
	l.state(nil)

	written := make(chan struct{})
	go func() { defer close(written); l.send(c) }()
	watched := make(chan struct{})
	go func() { defer close(watched); l.watch(c) }()
	err = l.receive(c, reader)
	l.mu.Lock()
	l.loseLocked(c, err)
	lost := c.lost
	l.mu.Unlock()
	close(c.stopped)
	<-written
	<-watched
	// Told before another can take over, so the order of states holds.
	l.state(lost)
	l.mu.Lock()
	l.carrier = nil
	ended := l.err != nil
	if l.closing && !ended {
		// It broke before the end was sent: nothing waits for another.
		l.failLocked(ErrClosed)
		ended = true
	}
	l.mu.Unlock()
	l.cond.Broadcast()
	if ended {
		return true, nil
	}
	return true, lost
}

func (l *Link) state(lost error) {
	if l.options.OnState == nil {
		return
	}
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	l.options.OnState(lost)
}

// ackLocked forgets what the other side has.
func (l *Link) ackLocked(offset int64) error {
	if offset < l.acked || offset > l.written {
		return fmt.Errorf("the other side acknowledged byte %d of %d to %d", offset, l.acked, l.written)
	}
	l.out = l.out[offset-l.acked:]
	if len(l.out) == 0 {
		l.out = nil
	}
	l.acked = offset
	return nil
}

// receive reads what the connection carries until it breaks.
func (l *Link) receive(c *carrier, r *bufio.Reader) error {
	for {
		kind, payload, err := readPacket(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("the connection ended")
			}
			return err
		}
		l.mu.Lock()
		if c.lost != nil {
			err := c.lost
			l.mu.Unlock()
			return err
		}
		c.heard = time.Now()
		switch kind {
		case packetData:
			offset := int64(binary.BigEndian.Uint64(payload))
			if offset != l.received {
				err = fmt.Errorf("the other side continues at byte %d, not %d", offset, l.received)
				break
			}
			data := payload[8:]
			for len(l.in) >= maxUnread && c.lost == nil {
				c.waiting = true
				l.cond.Wait()
			}
			c.waiting, c.heard = false, time.Now()
			if c.lost != nil {
				err = c.lost
				break
			}
			l.in = append(l.in, data...)
			l.received += int64(len(data))
			if l.received-c.ackSent >= ackEvery {
				c.ackDue = true
			}
		case packetAck:
			offset := int64(binary.BigEndian.Uint64(payload))
			if offset > c.sent {
				err = fmt.Errorf("the other side acknowledged byte %d, but was sent %d", offset, c.sent)
				break
			}
			err = l.ackLocked(offset)
		case packetEnd:
			var end ending
			_ = json.Unmarshal(payload, &end)
			err = io.EOF
			if end.Reason != "" {
				err = &GoneError{Reason: end.Reason}
			}
			l.failLocked(err)
		}
		l.mu.Unlock()
		l.cond.Broadcast()
		if err != nil {
			return err
		}
	}
}

// send gives the connection what the other side lacks, until it breaks.
func (l *Link) send(c *carrier) {
	for {
		l.mu.Lock()
		for c.lost == nil && !c.ackDue && c.sent == l.written && !l.closing {
			l.cond.Wait()
		}
		if c.lost != nil {
			l.mu.Unlock()
			return
		}
		var kind byte
		var payload []byte
		switch {
		case c.ackDue:
			kind, payload = packetAck, binary.BigEndian.AppendUint64(nil, uint64(l.received))
			c.ackDue, c.ackSent = false, l.received
		case c.sent < l.written:
			from := c.sent - l.acked
			data := l.out[from:min(from+maxData, int64(len(l.out)))]
			kind, payload = packetData, append(binary.BigEndian.AppendUint64(make([]byte, 0, 8+len(data)), uint64(c.sent)), data...)
			c.sent += int64(len(data))
		default:
			kind, payload = packetEnd, encode(ending{Reason: l.reason})
		}
		l.mu.Unlock()
		err := writePacket(c.conn, kind, payload)
		if err == nil && kind == packetEnd {
			l.fail(ErrClosed)
			return
		}
		if err != nil {
			l.mu.Lock()
			l.loseLocked(c, err)
			l.mu.Unlock()
			return
		}
	}
}

// watch shows the other side that this one is alive, and gives up a
// connection that carries nothing.
func (l *Link) watch(c *carrier) {
	ticker := time.NewTicker(min(l.options.Ping, l.options.Silence/4))
	defer ticker.Stop()
	pinged := time.Now()
	for {
		select {
		case <-c.stopped:
			return
		case <-ticker.C:
		}
		l.mu.Lock()
		if c.lost == nil && !c.waiting && time.Since(c.heard) > l.options.Silence {
			l.loseLocked(c, fmt.Errorf("no sign of the other side for %s", l.options.Silence))
		}
		if time.Since(pinged) >= l.options.Ping {
			pinged = time.Now()
			c.ackDue = true
		}
		l.mu.Unlock()
		l.cond.Broadcast()
	}
}

// Refuse answers a connection for a slot agent that is gone, in its place.
func Refuse(w io.Writer, reason string) error {
	if reason == "" {
		reason = "it is not running"
	}
	return writePacket(w, packetEnd, encode(ending{Reason: reason}))
}

func encode(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}

func writePacket(w io.Writer, kind byte, payload []byte) error {
	packet := make([]byte, headerSize, headerSize+len(payload))
	packet[0] = kind
	binary.BigEndian.PutUint32(packet[1:], uint32(len(payload)))
	_, err := w.Write(append(packet, payload...))
	return err
}

func readPacket(r io.Reader) (byte, []byte, error) {
	var header [headerSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			err = io.EOF
		}
		return 0, nil, err
	}
	kind, size := header[0], binary.BigEndian.Uint32(header[1:])
	valid := false
	switch kind {
	case packetData:
		valid = size > 8 && size <= 8+maxData
	case packetAck:
		valid = size == 8
	case packetHello, packetEnd:
		valid = size <= maxControl
	}
	if !valid {
		return 0, nil, fmt.Errorf("invalid packet of type %d and %d bytes", kind, size)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return kind, payload, nil
}

func readHello(r io.Reader) (hello, error) {
	kind, payload, err := readPacket(r)
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = errors.New("the connection ended before it started")
		}
		return hello{}, err
	}
	if kind == packetEnd {
		var end ending
		_ = json.Unmarshal(payload, &end)
		return hello{}, &GoneError{Reason: end.Reason}
	}
	var h hello
	if kind != packetHello || json.Unmarshal(payload, &h) != nil {
		return hello{}, errors.New("the connection did not start with a hello")
	}
	if h.Version != version {
		return hello{}, fmt.Errorf("the other side speaks version %d, not %d", h.Version, version)
	}
	return h, nil
}
