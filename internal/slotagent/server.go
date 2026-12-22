package slotagent

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/regb/workitem/internal/slotchannel"
)

// presence is what the slot agent knows of the host: whether it is there,
// and whether it stayed away too long. The zero value is a host that is
// always there.
type presence struct {
	// wait waits until the host is there.
	wait func(context.Context) error
	// orphaned is closed once the host stayed away too long, for reason.
	orphaned <-chan struct{}
	reason   string
}

// Serve answers the host over session until it ends. Processes it started
// are stopped when the session ends.
func Serve(ctx context.Context, session *slotchannel.Session) error {
	return serve(ctx, session, &presence{})
}

func serve(ctx context.Context, session *slotchannel.Session, host *presence) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		stream, err := session.Accept()
		if err != nil {
			cancel()
			if errors.Is(err, slotchannel.ErrEnded) || errors.Is(err, io.EOF) || errors.Is(err, slotchannel.ErrClosed) {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveStream(ctx, session, stream, host)
		}()
	}
}

func serveStream(ctx context.Context, session *slotchannel.Session, stream *slotchannel.Stream, host *presence) {
	switch stream.Kind {
	case KindExec:
		serveExec(ctx, stream, host)
	case KindDial:
		conn, err := dial(ctx, stream.Target)
		if err != nil {
			_ = stream.Close()
			return
		}
		slotchannel.Join(stream, conn)
	case KindListen:
		serveListen(ctx, session, stream, host)
	case KindWrite:
		_, _ = io.WriteString(stream, answerLine(writeFile(stream.Target, stream))+"\n")
		_ = stream.CloseWrite()
		_, _ = io.Copy(io.Discard, stream)
		_ = stream.Close()
	case KindMirror:
		serveMirror(ctx, stream)
	case KindKnown:
		serveKnown(stream)
	case KindEvents:
		serveEvents(ctx, stream)
	default:
		_ = stream.Close()
	}
}

// recordWriter serializes a process's output into records.
type recordWriter struct {
	mu     *sync.Mutex
	stream io.Writer
	kind   byte
}

func (w recordWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	written := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > maxRecord {
			chunk = chunk[:maxRecord]
		}
		if err := writeRecord(w.stream, w.kind, chunk); err != nil {
			return written, err
		}
		written += len(chunk)
		p = p[len(chunk):]
	}
	return written, nil
}

func serveExec(ctx context.Context, stream *slotchannel.Stream, host *presence) {
	reader := bufio.NewReaderSize(stream, 64<<10)
	var request ExecRequest
	fail := func(err error) {
		var mu sync.Mutex
		_, _ = recordWriter{&mu, stream, recordStderr}.Write([]byte("wi slot agent: " + err.Error() + "\n"))
		exitRecord(stream, &mu, 255)
		_ = stream.CloseWrite()
		_ = stream.Close()
	}
	if err := readLine(reader, maxRequest, &request); err != nil {
		fail(fmt.Errorf("read exec request: %w", err))
		return
	}
	if len(request.Argv) == 0 {
		fail(errors.New("exec request has no command"))
		return
	}
	env := processEnvironment(os.Environ(), request)
	path, err := lookPath(request.Argv[0], env)
	if err != nil {
		fail(fmt.Errorf("%s: %w", request.Argv[0], err))
		return
	}
	cmd := exec.Command(path, request.Argv[1:]...)
	cmd.Args[0] = request.Argv[0]
	cmd.Env = env
	cmd.Dir = request.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var mu sync.Mutex
	cmd.Stdout = recordWriter{&mu, stream, recordStdout}
	cmd.Stderr = recordWriter{&mu, stream, recordStderr}
	flush := func() {}
	if request.DropOutput {
		output := newDroppingOutput()
		stdout, stderr := cmd.Stdout, cmd.Stderr
		cmd.Stdout, cmd.Stderr = output.writer(stdout), output.writer(stderr)
		flush = output.close
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		fail(err)
		return
	}
	if err := cmd.Start(); err != nil {
		fail(err)
		return
	}
	// The group is killed only while its leader is not reaped: after that
	// its ID may name another process's group.
	var stopMu sync.Mutex
	reaped := false
	signal := func(signal syscall.Signal) {
		stopMu.Lock()
		defer stopMu.Unlock()
		if !reaped {
			_ = syscall.Kill(-cmd.Process.Pid, signal)
		}
	}
	stop := func() { signal(syscall.SIGKILL) }
	// stdin: the host closing its side closes the process's stdin; the host
	// resetting the stream, or the session ending, stops the process.
	go func() {
		_, _ = io.Copy(stdin, reader)
		_ = stdin.Close()
	}()
	exited := make(chan struct{})
	orphaned := false
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-ctx.Done():
		case <-stream.Abandoned():
		case <-exited:
			return
		case <-host.orphaned:
			// Nobody waits: let it end by itself first.
			orphaned = true
			signal(syscall.SIGTERM)
			select {
			case <-ctx.Done():
			case <-stream.Abandoned():
			case <-exited:
				return
			case <-time.After(orphanGrace):
			}
		}
		stop()
	}()
	waitErr := cmd.Wait()
	close(exited)
	<-watched
	// Children may outlive the process in its group: stop them, then forget
	// the group.
	stop()
	stopMu.Lock()
	reaped = true
	stopMu.Unlock()
	code := 0
	if waitErr != nil {
		code = -1
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		}
	}
	if len(request.Finally) > 0 {
		runFinally(request.Finally, env, request.Dir)
	}
	flush()
	if orphaned {
		_, _ = recordWriter{&mu, stream, recordStopped}.Write([]byte(host.reason))
	}
	exitRecord(stream, &mu, code)
	_ = stream.CloseWrite()
}

// orphanGrace is how long a process nobody came back to has to end by
// itself.
const orphanGrace = 5 * time.Second

// runFinally runs what an exec asked to run after its process.
func runFinally(argv, env []string, dir string) {
	path, err := lookPath(argv[0], env)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Env, cmd.Dir = env, dir
	_ = cmd.Run()
}

func exitRecord(w io.Writer, mu *sync.Mutex, code int) {
	var payload [4]byte
	binary.BigEndian.PutUint32(payload[:], uint32(int32(code)))
	mu.Lock()
	defer mu.Unlock()
	_ = writeRecord(w, recordExit, payload[:])
}

// processEnvironment is the slot agent's environment with the request's
// variables set over it, then PathPrepend put first on PATH.
func processEnvironment(base []string, request ExecRequest) []string {
	values := map[string]string{}
	for _, entry := range base {
		if key, value, ok := strings.Cut(entry, "="); ok {
			values[key] = value
		}
	}
	for key, value := range request.Env {
		values[key] = value
	}
	if len(request.PathPrepend) > 0 {
		path := strings.Join(request.PathPrepend, string(os.PathListSeparator))
		if current := values["PATH"]; current != "" {
			path += string(os.PathListSeparator) + current
		}
		values["PATH"] = path
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+values[key])
	}
	return env
}

// lookPath finds a command on the PATH the process gets, not the slot
// agent's own.
func lookPath(name string, env []string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			for _, dir := range filepath.SplitList(value) {
				candidate := filepath.Join(dir, name)
				if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
					return candidate, nil
				}
			}
		}
	}
	return "", exec.ErrNotFound
}

// maxForwards bounds the connections of one listen carried at once, well
// within the streams a session may hold: more wait to be accepted.
const maxForwards = 96

func serveListen(ctx context.Context, session *slotchannel.Session, stream *slotchannel.Stream, host *presence) {
	path := stream.Target
	listener, err := listenSocket(path)
	answer := "ok"
	if err != nil {
		answer = strings.ReplaceAll(err.Error(), "\n", " ")
	}
	// The host waits for this before relying on the socket.
	if _, werr := io.WriteString(stream, answer+"\n"); werr != nil || err != nil {
		if listener != nil {
			_ = listener.Close()
		}
		_ = stream.Close()
		return
	}
	go func() {
		// The host ending the stream, or the session, stops listening.
		_, _ = io.Copy(io.Discard, stream)
		_ = listener.Close()
	}()
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	defer os.Remove(path)
	defer stream.Close()
	places := make(chan struct{}, maxForwards)
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		select {
		case places <- struct{}{}:
		case <-ctx.Done():
			_ = conn.Close()
			return
		}
		go func() {
			defer func() { <-places }()
			// A connection made while the host is away waits for it. One
			// given up meanwhile never reaches the host: what it asked for
			// may have been asked again.
			if host.wait != nil {
				if host.wait(ctx) != nil || hungUp(conn) {
					_ = conn.Close()
					return
				}
			}
			forward, err := session.Open(KindForward, path)
			if err != nil {
				_ = conn.Close()
				return
			}
			slotchannel.Join(forward, conn)
		}()
	}
}

// hungUp reports a connection whose other side closed it.
func hungUp(conn net.Conn) bool {
	socket, ok := conn.(syscall.Conn)
	if !ok {
		return false
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return true
	}
	closed := false
	err = raw.Control(func(fd uintptr) {
		// With POLLOUT, macOS too reports a peer gone in both directions, and
		// not one that only wrote its last.
		poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
		if n, err := unix.Poll(poll, 0); err == nil && n > 0 {
			closed = poll[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0
		}
	})
	return closed || err != nil
}

func listenSocket(path string) (net.Listener, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("socket path %q is not absolute", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

// dial retries briefly: a process creates its sockets as it starts.
func dial(ctx context.Context, path string) (net.Conn, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err == nil || time.Now().After(deadline) || ctx.Err() != nil {
			return conn, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func writeFile(path string, r io.Reader) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("path %q is not absolute", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	written, err := io.Copy(temporary, io.LimitReader(r, MaxWriteFile+1))
	if err != nil {
		_ = temporary.Close()
		return err
	}
	if written > MaxWriteFile {
		_ = temporary.Close()
		return fmt.Errorf("file is larger than %d bytes", MaxWriteFile)
	}
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}
