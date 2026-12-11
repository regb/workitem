package slotchannel

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func pair(t *testing.T) (*Session, *Session) {
	t.Helper()
	hostR, slotW := io.Pipe()
	slotR, hostW := io.Pipe()
	host := New(hostR, hostW, hostW, true)
	box := New(slotR, slotW, slotW, false)
	t.Cleanup(func() { host.Close(); box.Close() })
	return host, box
}

func TestStreamsInBothDirections(t *testing.T) {
	host, box := pair(t)
	out, err := host.Open("echo", "target-1")
	if err != nil {
		t.Fatal(err)
	}
	in, err := box.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if in.Kind != "echo" || in.Target != "target-1" {
		t.Fatalf("accepted %q %q", in.Kind, in.Target)
	}
	big := bytes.Repeat([]byte("x"), 3*maxPayload+17)
	go func() {
		out.Write(big)
		out.CloseWrite()
	}()
	got, err := io.ReadAll(in)
	if err != nil || !bytes.Equal(got, big) {
		t.Fatalf("read %d bytes, %v", len(got), err)
	}
	// The other direction still works after half-close.
	in.Write([]byte("reply"))
	in.CloseWrite()
	reply, err := io.ReadAll(out)
	if err != nil || string(reply) != "reply" {
		t.Fatalf("reply %q, %v", reply, err)
	}

	// The box side opens streams too.
	back, err := box.Open("forward", "events")
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := host.Accept()
	if err != nil || accepted.Target != "events" {
		t.Fatalf("host accepted %+v, %v", accepted, err)
	}
	back.Write([]byte("hi"))
	back.CloseWrite()
	if data, _ := io.ReadAll(accepted); string(data) != "hi" {
		t.Fatalf("host read %q", data)
	}
}

func TestSlowReaderSlowsItsWriterOnly(t *testing.T) {
	host, box := pair(t)
	slow, _ := host.Open("slow", "")
	fast, _ := host.Open("fast", "")
	slowIn, _ := box.Accept()
	fastIn, _ := box.Accept()
	flood := bytes.Repeat([]byte("s"), 4*window)
	wrote := make(chan int, 1)
	go func() {
		n, _ := slow.Write(flood)
		wrote <- n
	}()
	// The writer stops at the window while nobody reads...
	time.Sleep(200 * time.Millisecond)
	select {
	case n := <-wrote:
		t.Fatalf("a write of %d bytes finished with nobody reading", n)
	default:
	}
	slowIn.mu.Lock()
	unread := slowIn.unread
	slowIn.mu.Unlock()
	if unread > window {
		t.Fatalf("%d bytes buffered, beyond the %d-byte window", unread, window)
	}
	// ...and another stream still flows.
	fast.Write([]byte("quick"))
	buf := make([]byte, 5)
	done := make(chan struct{})
	go func() {
		io.ReadFull(fastIn, buf)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a stream nobody reads blocked another")
	}
	// Reading lets the writer finish, with every byte.
	got, err := io.ReadAll(io.LimitReader(slowIn, int64(len(flood))))
	if err != nil || !bytes.Equal(got, flood) {
		t.Fatalf("read %d bytes, %v", len(got), err)
	}
	if n := <-wrote; n != len(flood) {
		t.Fatalf("wrote %d bytes", n)
	}
}

func TestBlockedWriterEndsWithItsSession(t *testing.T) {
	host, box := pair(t)
	out, _ := host.Open("x", "")
	box.Accept()
	result := make(chan error, 1)
	go func() {
		_, err := out.Write(bytes.Repeat([]byte("x"), 2*window))
		result <- err
	}()
	time.Sleep(100 * time.Millisecond)
	box.Close()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("a write blocked on a window succeeded after the session ended")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a writer blocked on its window outlived the session")
	}
}

func TestOverrunningPeerEndsSession(t *testing.T) {
	r, w := io.Pipe()
	s := New(r, io.Discard, nil, true)
	go func() {
		open := []byte(`{"kind":"x"}`)
		header := func(kind byte, id uint32, size int) []byte {
			h := make([]byte, headerSize)
			h[0] = kind
			binary.BigEndian.PutUint32(h[1:5], id)
			binary.BigEndian.PutUint32(h[5:9], uint32(size))
			return h
		}
		w.Write(append(header(frameOpen, 2, len(open)), open...))
		chunk := bytes.Repeat([]byte("x"), maxPayload)
		for i := 0; i <= window/maxPayload; i++ {
			if _, err := w.Write(append(header(frameData, 2, len(chunk)), chunk...)); err != nil {
				return
			}
		}
	}()
	select {
	case <-s.Done():
		if !strings.Contains(s.Err().Error(), "window") {
			t.Fatalf("err = %v", s.Err())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a peer ignoring its window was accepted")
	}
}

func TestSessionEndEndsStreams(t *testing.T) {
	host, box := pair(t)
	out, _ := host.Open("x", "")
	in, _ := box.Accept()
	host.Close()
	if _, err := io.ReadAll(in); err == nil {
		t.Fatal("a stream outlived its session")
	}
	if _, err := out.Write([]byte("late")); err == nil {
		t.Fatal("wrote to a closed session")
	}
	select {
	case <-box.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the other side did not notice the end")
	}
	if _, err := box.Open("y", ""); err == nil {
		t.Fatal("opened a stream on an ended session")
	}
}

func TestResetStopsWriter(t *testing.T) {
	host, box := pair(t)
	out, _ := host.Open("x", "")
	in, _ := box.Accept()
	in.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := out.Write([]byte("data")); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("writes kept succeeding after the reader reset")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := out.Read(make([]byte, 1)); err == nil || err == io.EOF {
		t.Fatalf("read after reset returned %v", err)
	}
}

func TestJoinCarriesUnixConnections(t *testing.T) {
	host, box := pair(t)
	dir := t.TempDir()
	listener, err := net.Listen("unix", dir+"/s")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		data, _ := io.ReadAll(conn)
		conn.Write([]byte(strings.ToUpper(string(data))))
		conn.Close()
	}()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		stream, err := box.Accept()
		if err != nil {
			return
		}
		conn, err := net.Dial("unix", stream.Target)
		if err != nil {
			stream.Close()
			return
		}
		Join(stream, conn)
	}()
	stream, _ := host.Open("dial", dir+"/s")
	stream.Write([]byte("hello"))
	stream.CloseWrite()
	reply, err := io.ReadAll(stream)
	if err != nil || string(reply) != "HELLO" {
		t.Fatalf("reply %q, %v", reply, err)
	}
	wg.Wait()
}

func TestRejectsMalformedFrames(t *testing.T) {
	r, w := io.Pipe()
	s := New(r, io.Discard, nil, true)
	go w.Write([]byte{9, 0, 0, 0, 1, 0, 0, 0, 0})
	select {
	case <-s.Done():
		if s.Err() == nil || !strings.Contains(s.Err().Error(), "unknown") {
			t.Fatalf("err = %v", s.Err())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an unknown frame was accepted")
	}
	r2, w2 := io.Pipe()
	s2 := New(r2, io.Discard, nil, true)
	go w2.Write([]byte{frameData, 0, 0, 0, 1, 0xff, 0xff, 0xff, 0xff})
	<-s2.Done()
	if s2.Err() == nil || !strings.Contains(s2.Err().Error(), "too large") {
		t.Fatalf("err = %v", s2.Err())
	}
}

// frame encodes one raw frame, as a hostile peer would write it.
func frame(kind byte, id uint32, payload []byte) []byte {
	var header [headerSize]byte
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:5], id)
	binary.BigEndian.PutUint32(header[5:9], uint32(len(payload)))
	return append(header[:], payload...)
}

// hostile starts the daemon's side of a session fed by raw frames, and
// returns why it ended.
func hostile(t *testing.T, frames ...[]byte) error {
	t.Helper()
	r, w := io.Pipe()
	s := New(r, io.Discard, nil, true)
	go func() {
		for _, f := range frames {
			if _, err := w.Write(f); err != nil {
				return
			}
		}
	}()
	// Accept what the peer opens, as a server would.
	go func() {
		for {
			if _, err := s.Accept(); err != nil {
				return
			}
		}
	}()
	select {
	case <-s.Done():
		return s.Err()
	case <-time.After(5 * time.Second):
		t.Fatal("the session accepted a hostile peer")
		return nil
	}
}

func TestHostilePeers(t *testing.T) {
	open := []byte(`{"kind":"dial","target":"x"}`)
	many := [][]byte{}
	for id := uint32(2); id <= 2*(maxStreams+1); id += 2 {
		many = append(many, frame(frameOpen, id, open))
	}
	for name, test := range map[string]struct {
		frames [][]byte
		want   string
	}{
		"odd stream from the slot":  {[][]byte{frame(frameOpen, 1, open)}, "wrong side"},
		"stream opened twice":       {[][]byte{frame(frameOpen, 2, open), frame(frameOpen, 2, open)}, "opened twice"},
		"open without a kind":       {[][]byte{frame(frameOpen, 2, []byte(`{"target":"x"}`))}, "invalid"},
		"open that is not JSON":     {[][]byte{frame(frameOpen, 2, []byte("nope"))}, "invalid"},
		"short window frame":        {[][]byte{frame(frameOpen, 2, open), frame(frameWindow, 2, []byte{1})}, "window"},
		"too many streams":          {many, "more than"},
		"data past the window":      {append([][]byte{frame(frameOpen, 2, open)}, overrun(2)...), "overran"},
		"payload larger than frame": {[][]byte{{frameData, 0, 0, 0, 2, 0, 1, 0, 0}}, "too large"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := hostile(t, test.frames...); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ended with %v, want %q", err, test.want)
			}
		})
	}
}

// overrun is more data on a stream than its window allows, with nobody
// reading it.
func overrun(id uint32) [][]byte {
	chunk := bytes.Repeat([]byte("x"), maxPayload)
	frames := [][]byte{}
	for sent := 0; sent <= window; sent += maxPayload {
		frames = append(frames, frame(frameData, id, chunk))
	}
	return frames
}
