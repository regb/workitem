// Package slotchannel multiplexes byte streams over one connection: the
// stdio of a slot driver's exec, between the daemon's side and the slot agent.
//
// A frame is a 9-byte header (type, stream ID, payload length) and its
// payload. Either side opens streams; the opener names a kind and a target.
// Streams close each direction independently, like TCP half-close. Each
// stream buffers what it receives, so one slow reader never blocks the
// others.
package slotchannel

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

const (
	frameOpen  byte = 1
	frameData  byte = 2
	frameClose byte = 3 // the sender writes no more
	frameReset byte = 4 // the sender abandons the stream
	// frameWindow lets the peer send more: its 4-byte payload is how many
	// bytes this side has read since the last one.
	frameWindow byte = 5

	headerSize = 9
	// maxPayload bounds one frame; larger writes are split.
	maxPayload = 32 << 10
	// maxOpen bounds an open frame's description.
	maxOpen = 4 << 10
	// window is how many unread bytes a stream accepts. A writer waits
	// once the reader has that much unread, so a slow reader slows its
	// writer instead of growing memory without bound.
	window = 256 << 10
	// maxStreams bounds the streams a peer keeps open at once, so with the
	// window it bounds what a peer can make this side buffer.
	maxStreams = 256
)

// ErrClosed reports use of a closed session or stream.
var ErrClosed = errors.New("slot channel closed")

// ErrEnded is what a stream reads when its session ended before the peer
// closed it.
var ErrEnded = errors.New("slot channel ended")

type openFrame struct {
	Kind   string `json:"kind"`
	Target string `json:"target,omitempty"`
}

// Session is one side of a multiplexed connection.
type Session struct {
	writeMu sync.Mutex
	w       io.Writer
	closer  io.Closer

	mu       sync.Mutex
	streams  map[uint32]*Stream
	nextID   uint32
	accepted chan *Stream
	err      error
	done     chan struct{}
}

// New starts a session over r and w. The initiator (the daemon's side)
// numbers its streams odd, the other side even, so IDs never collide.
// closer, when set, is closed with the session.
func New(r io.Reader, w io.Writer, closer io.Closer, initiator bool) *Session {
	s := &Session{w: w, closer: closer, streams: map[uint32]*Stream{}, nextID: 2, accepted: make(chan *Stream, 16), done: make(chan struct{})}
	if initiator {
		s.nextID = 1
	}
	go s.read(bufio.NewReaderSize(r, 64<<10))
	return s
}

// Done is closed when the session ends; Err then says why.
func (s *Session) Done() <-chan struct{} { return s.done }

func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close ends the session and every stream.
func (s *Session) Close() error {
	s.fail(ErrClosed)
	return nil
}

func (s *Session) fail(err error) {
	s.mu.Lock()
	if s.err != nil {
		s.mu.Unlock()
		return
	}
	s.err = err
	streams := s.streams
	s.streams = map[uint32]*Stream{}
	close(s.done)
	s.mu.Unlock()
	// A stream the peer had not closed did not end cleanly, whatever ended
	// the session: never report io.EOF for it.
	streamErr := err
	if errors.Is(err, io.EOF) {
		streamErr = ErrEnded
	}
	for _, stream := range streams {
		stream.receiveEnd(streamErr)
		stream.markWriteClosed()
		stream.abandon()
	}
	if s.closer != nil {
		_ = s.closer.Close()
	}
}

// Open starts a stream of the given kind towards target.
func (s *Session) Open(kind, target string) (*Stream, error) {
	payload, err := json.Marshal(openFrame{Kind: kind, Target: target})
	if err != nil {
		return nil, err
	}
	if len(payload) > maxOpen {
		return nil, fmt.Errorf("slot channel open is too long")
	}
	s.mu.Lock()
	if s.err != nil {
		s.mu.Unlock()
		return nil, s.err
	}
	id := s.nextID
	s.nextID += 2
	stream := newStream(s, id, kind, target)
	s.streams[id] = stream
	s.mu.Unlock()
	if err := s.writeFrame(frameOpen, id, payload); err != nil {
		return nil, err
	}
	return stream, nil
}

// Accept returns the next stream the other side opened.
func (s *Session) Accept() (*Stream, error) {
	select {
	case stream := <-s.accepted:
		return stream, nil
	case <-s.done:
		// Deliver streams that arrived before the end.
		select {
		case stream := <-s.accepted:
			return stream, nil
		default:
		}
		return nil, s.Err()
	}
}

func (s *Session) writeFrame(kind byte, id uint32, payload []byte) error {
	var header [headerSize]byte
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:5], id)
	binary.BigEndian.PutUint32(header[5:9], uint32(len(payload)))
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.Err(); err != nil {
		return err
	}
	if _, err := s.w.Write(header[:]); err != nil {
		s.fail(fmt.Errorf("write slot channel: %w", err))
		return err
	}
	if len(payload) > 0 {
		if _, err := s.w.Write(payload); err != nil {
			s.fail(fmt.Errorf("write slot channel: %w", err))
			return err
		}
	}
	return nil
}

func (s *Session) read(r io.Reader) {
	var header [headerSize]byte
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.EOF
			}
			s.fail(err)
			return
		}
		kind, id, size := header[0], binary.BigEndian.Uint32(header[1:5]), binary.BigEndian.Uint32(header[5:9])
		if size > maxPayload {
			s.fail(fmt.Errorf("slot channel frame of %d bytes is too large", size))
			return
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(r, payload); err != nil {
			s.fail(fmt.Errorf("read slot channel: %w", err))
			return
		}
		switch kind {
		case frameOpen:
			var open openFrame
			if err := json.Unmarshal(payload, &open); err != nil || open.Kind == "" {
				s.fail(fmt.Errorf("invalid slot channel open frame"))
				return
			}
			s.mu.Lock()
			if _, exists := s.streams[id]; exists || id%2 == s.nextID%2 {
				s.mu.Unlock()
				s.fail(fmt.Errorf("slot channel stream %d opened twice or by the wrong side", id))
				return
			}
			if len(s.streams) >= maxStreams {
				s.mu.Unlock()
				s.fail(fmt.Errorf("slot channel peer opened more than %d streams", maxStreams))
				return
			}
			stream := newStream(s, id, open.Kind, open.Target)
			s.streams[id] = stream
			s.mu.Unlock()
			select {
			case s.accepted <- stream:
			case <-s.done:
				return
			}
		case frameData, frameClose, frameReset, frameWindow:
			s.mu.Lock()
			stream := s.streams[id]
			s.mu.Unlock()
			if stream == nil {
				// Data for a stream this side already forgot: ignore it.
				continue
			}
			switch kind {
			case frameData:
				if !stream.receive(payload) {
					s.fail(fmt.Errorf("slot channel stream %d overran its window", id))
					return
				}
			case frameWindow:
				if len(payload) != 4 {
					s.fail(fmt.Errorf("invalid slot channel window frame"))
					return
				}
				stream.grant(int64(binary.BigEndian.Uint32(payload)))
			case frameClose:
				stream.receiveEnd(io.EOF)
			case frameReset:
				stream.receiveEnd(fmt.Errorf("slot channel stream reset by peer"))
				stream.markWriteClosed()
				stream.abandon()
			}
			stream.forgetIfDone()
		default:
			s.fail(fmt.Errorf("unknown slot channel frame type %d", kind))
			return
		}
	}
}

// Stream is one bidirectional byte stream.
type Stream struct {
	session *Session
	id      uint32
	// Kind and Target are what the opener asked for.
	Kind, Target string

	mu          sync.Mutex
	cond        *sync.Cond
	buffered    [][]byte
	unread      int64
	readErr     error
	writeClosed bool
	// credit is how much more this side may send; consumed counts bytes
	// read and not yet granted back to the peer.
	credit, consumed int64
	// abandoned is closed when the peer resets the stream or the session
	// ends, even after the peer closed its write side.
	abandoned     chan struct{}
	abandonedOnce sync.Once
}

// Abandoned is closed once the peer resets the stream, or the session ends:
// unlike Read, it reports that after the peer closed its write side too.
func (st *Stream) Abandoned() <-chan struct{} { return st.abandoned }

func (st *Stream) abandon() { st.abandonedOnce.Do(func() { close(st.abandoned) }) }

func newStream(s *Session, id uint32, kind, target string) *Stream {
	stream := &Stream{session: s, id: id, Kind: kind, Target: target, credit: window, abandoned: make(chan struct{})}
	stream.cond = sync.NewCond(&stream.mu)
	return stream
}

// receive buffers data from the peer, and reports false when the peer sent
// more than its window allowed.
func (st *Stream) receive(p []byte) bool {
	if len(p) == 0 {
		return true
	}
	st.mu.Lock()
	if st.readErr == nil {
		st.unread += int64(len(p))
		if st.unread > window {
			st.mu.Unlock()
			return false
		}
		st.buffered = append(st.buffered, p)
	}
	st.mu.Unlock()
	st.cond.Broadcast()
	return true
}

// grant lets this side send n more bytes.
func (st *Stream) grant(n int64) {
	st.mu.Lock()
	st.credit += n
	st.mu.Unlock()
	st.cond.Broadcast()
}

func (st *Stream) receiveEnd(err error) {
	st.mu.Lock()
	if st.readErr == nil {
		st.readErr = err
	}
	st.mu.Unlock()
	st.cond.Broadcast()
}

func (st *Stream) markWriteClosed() {
	st.mu.Lock()
	st.writeClosed = true
	st.mu.Unlock()
	st.cond.Broadcast()
}

// forgetIfDone drops a stream once both directions have ended and nothing
// is left to read.
func (st *Stream) forgetIfDone() {
	st.mu.Lock()
	done := st.readErr != nil && st.writeClosed && len(st.buffered) == 0
	st.mu.Unlock()
	if done {
		st.session.mu.Lock()
		if st.session.streams[st.id] == st {
			delete(st.session.streams, st.id)
		}
		st.session.mu.Unlock()
	}
}

func (st *Stream) Read(p []byte) (int, error) {
	st.mu.Lock()
	for len(st.buffered) == 0 && st.readErr == nil {
		st.cond.Wait()
	}
	if len(st.buffered) == 0 {
		err := st.readErr
		st.mu.Unlock()
		st.forgetIfDone()
		return 0, err
	}
	n := copy(p, st.buffered[0])
	if n == len(st.buffered[0]) {
		st.buffered[0] = nil
		st.buffered = st.buffered[1:]
	} else {
		st.buffered[0] = st.buffered[0][n:]
	}
	st.unread -= int64(n)
	st.consumed += int64(n)
	// Grant back in batches, half a window at a time.
	var grant int64
	if st.consumed >= window/2 {
		grant, st.consumed = st.consumed, 0
	}
	st.mu.Unlock()
	if grant > 0 {
		var payload [4]byte
		binary.BigEndian.PutUint32(payload[:], uint32(grant))
		_ = st.session.writeFrame(frameWindow, st.id, payload[:])
	}
	return n, nil
}

func (st *Stream) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		st.mu.Lock()
		for st.credit <= 0 && !st.writeClosed && st.session.Err() == nil {
			st.cond.Wait()
		}
		closed, credit := st.writeClosed, st.credit
		st.mu.Unlock()
		if closed {
			return written, ErrClosed
		}
		if err := st.session.Err(); err != nil {
			return written, err
		}
		chunk := p
		if len(chunk) > maxPayload {
			chunk = chunk[:maxPayload]
		}
		if int64(len(chunk)) > credit {
			chunk = chunk[:credit]
		}
		st.mu.Lock()
		st.credit -= int64(len(chunk))
		st.mu.Unlock()
		// The frame owns its bytes once queued: copy them.
		if err := st.session.writeFrame(frameData, st.id, append([]byte(nil), chunk...)); err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

// CloseWrite tells the other side this side writes no more.
func (st *Stream) CloseWrite() error {
	st.mu.Lock()
	if st.writeClosed {
		st.mu.Unlock()
		return nil
	}
	st.writeClosed = true
	st.mu.Unlock()
	err := st.session.writeFrame(frameClose, st.id, nil)
	st.forgetIfDone()
	return err
}

// Close abandons the stream in both directions.
func (st *Stream) Close() error {
	st.mu.Lock()
	st.writeClosed = true
	if st.readErr == nil {
		st.readErr = ErrClosed
	}
	st.buffered = nil
	st.mu.Unlock()
	st.cond.Broadcast()
	// Even after CloseWrite, the peer must learn this side reads no more.
	err := st.session.writeFrame(frameReset, st.id, nil)
	st.forgetIfDone()
	if errors.Is(err, ErrClosed) {
		return nil
	}
	return err
}

// halfCloser is a connection that can close its write side alone.
type halfCloser interface {
	CloseWrite() error
}

// Join copies between a stream and a local connection in both directions
// until both have ended, then closes both.
func Join(stream *Stream, conn io.ReadWriteCloser) {
	var wg sync.WaitGroup
	wg.Add(2)
	// A direction that fails, rather than ending, aborts both: the other
	// would otherwise wait on a peer that is gone.
	abort := func() {
		_ = conn.Close()
		_ = stream.Close()
	}
	go func() {
		defer wg.Done()
		if _, err := io.Copy(stream, conn); err != nil {
			abort()
			return
		}
		_ = stream.CloseWrite()
	}()
	go func() {
		defer wg.Done()
		if _, err := io.Copy(conn, stream); err != nil {
			abort()
			return
		}
		if c, ok := conn.(halfCloser); ok {
			_ = c.CloseWrite()
		} else {
			_ = conn.Close()
		}
	}()
	wg.Wait()
	_ = conn.Close()
	_ = stream.Close()
}
