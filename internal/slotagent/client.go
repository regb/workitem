package slotagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/regb/workitem/internal/slotchannel"
	"github.com/regb/workitem/internal/slotlink"
)

// Client is the host's side of a slot agent's session.
type Client struct {
	session *slotchannel.Session
	// link carries the session across connections; nil when one connection
	// carries it, as in tests.
	link *hostLink

	mu       sync.Mutex
	forwards map[string]func(*slotchannel.Stream)
}

// NewClient starts the host's side of a session read from r and written to
// w, the slot agent's stdout and stdin. closer is closed with the session.
func NewClient(r io.Reader, w io.Writer, closer io.Closer) *Client {
	return newClient(r, w, closer, nil)
}

func newClient(r io.Reader, w io.Writer, closer io.Closer, link *hostLink) *Client {
	c := &Client{link: link, session: slotchannel.New(r, w, closer, true), forwards: map[string]func(*slotchannel.Stream){}}
	go c.accept()
	return c
}

// Done is closed when the session ends; Err then says why.
func (c *Client) Done() <-chan struct{} { return c.session.Done() }
func (c *Client) Close() error          { return c.session.Close() }

// Err is why the session ended, once it has.
func (c *Client) Err() error {
	err := c.session.Err()
	if err != nil && c.link != nil {
		var gone *slotlink.GoneError
		if errors.As(c.link.link.Err(), &gone) {
			return gone
		}
	}
	return err
}

// accept takes the streams the slot agent opens: only forwards of the
// sockets this side listens on. Anything else is refused.
func (c *Client) accept() {
	for {
		stream, err := c.session.Accept()
		if err != nil {
			return
		}
		c.mu.Lock()
		handle := c.forwards[stream.Target]
		c.mu.Unlock()
		if stream.Kind != KindForward || handle == nil {
			_ = stream.Close()
			continue
		}
		go handle(stream)
	}
}

// Exec runs a process in the slot. stdin, when set, is copied to the
// process; output goes to stdout and stderr. It returns the process's exit
// status, or -1 when it ended without one. Cancelling ctx stops the process.
func (c *Client) Exec(ctx context.Context, request ExecRequest, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	stream, err := c.session.Open(KindExec, "")
	if err != nil {
		return 0, err
	}
	defer stream.Close()
	if err := writeLine(stream, request); err != nil {
		return 0, err
	}
	defer context.AfterFunc(ctx, func() { _ = stream.Close() })()
	if stdin != nil {
		go func() {
			if _, err := io.Copy(stream, stdin); err == nil {
				_ = stream.CloseWrite()
			}
		}()
	} else {
		_ = stream.CloseWrite()
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	reader := bufio.NewReaderSize(stream, 64<<10)
	var stopped error
	for {
		kind, payload, err := readRecord(reader)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				err = errors.New("the slot agent ended the process's stream without its exit status")
			}
			return 0, err
		}
		switch kind {
		case recordStdout:
			if _, err := stdout.Write(payload); err != nil {
				return 0, err
			}
		case recordStderr:
			if _, err := stderr.Write(payload); err != nil {
				return 0, err
			}
		case recordStopped:
			stopped = &StoppedError{Reason: strings.ToValidUTF8(string(payload), "?")}
		case recordExit:
			return int(int32(binary.BigEndian.Uint32(payload))), stopped
		}
	}
}

// Dial connects to the Unix socket path in the slot. It fails at once while
// the slot is out of reach.
func (c *Client) Dial(path string) (*slotchannel.Stream, error) {
	if !c.Attached() {
		return nil, ErrDetached
	}
	return c.session.Open(KindDial, path)
}

// Listen has the slot agent listen on the Unix socket path in the slot, and
// hands each connection to handle, until the returned stop is called.
func (c *Client) Listen(path string, handle func(*slotchannel.Stream)) (stop func(), err error) {
	c.mu.Lock()
	if _, exists := c.forwards[path]; exists {
		c.mu.Unlock()
		return nil, fmt.Errorf("already listening on %s in the slot", path)
	}
	c.forwards[path] = handle
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.forwards, path)
		c.mu.Unlock()
	}
	stream, err := c.session.Open(KindListen, path)
	if err != nil {
		forget()
		return nil, err
	}
	// Only once the slot agent listens may a process in the slot connect.
	answer, err := readAnswer(stream)
	if err == nil && answer != "ok" {
		err = errors.New(answer)
	}
	if err != nil {
		forget()
		_ = stream.Close()
		return nil, fmt.Errorf("listen on %s in the slot: %w", path, err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			delete(c.forwards, path)
			c.mu.Unlock()
			_ = stream.Close()
		})
	}, nil
}

// WriteFile writes data to the file path in the slot, mode 0600.
func (c *Client) WriteFile(ctx context.Context, path string, data []byte) error {
	return c.WriteFrom(ctx, path, bytes.NewReader(data))
}

// WriteFrom writes what r holds to the file path in the slot, mode 0600,
// streamed: at most MaxWriteFile bytes.
func (c *Client) WriteFrom(ctx context.Context, path string, r io.Reader) error {
	stream, err := c.session.Open(KindWrite, path)
	if err != nil {
		return err
	}
	defer stream.Close()
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		select {
		case <-ctx.Done():
			_ = stream.Close()
		case <-stopped:
		}
	}()
	if _, err := io.Copy(stream, r); err != nil {
		return err
	}
	if err := stream.CloseWrite(); err != nil {
		return err
	}
	answer, err := readAnswer(stream)
	if err != nil {
		return fmt.Errorf("write %s in the slot: %w", path, err)
	}
	if answer != "ok" {
		return fmt.Errorf("write %s in the slot: %s", path, answer)
	}
	return nil
}

// readAnswer reads a one-line answer, byte by byte so that nothing after it
// is consumed, and bounded.
func readAnswer(r io.Reader) (string, error) {
	var line []byte
	var b [1]byte
	for len(line) < 4096 {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", err
		}
		if b[0] == '\n' {
			return strings.TrimSpace(string(line)), nil
		}
		line = append(line, b[0])
	}
	return "", errors.New("the slot agent's answer is too long")
}
