package slotagent

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/slotchannel"
	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) {
	// The test binary is also the wi of the slot.
	if len(os.Args) > 1 && os.Args[1] == Command {
		os.Exit(Main(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(testutil.RunIsolatedTests(m.Run))
}

// connected starts a slot agent serving a client over pipes.
func connected(t *testing.T) *Client {
	t.Helper()
	hostR, slotW := io.Pipe()
	slotR, hostW := io.Pipe()
	session := slotchannel.New(slotR, slotW, slotW, false)
	served := make(chan error, 1)
	go func() { served <- Serve(context.Background(), session) }()
	client := NewClient(hostR, hostW, hostW)
	t.Cleanup(func() {
		client.Close()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Error("the slot agent did not stop with its session")
		}
	})
	return client
}

func TestExecCarriesStdioAndExitStatus(t *testing.T) {
	client := connected(t)
	var stdout, stderr bytes.Buffer
	code, err := client.Exec(context.Background(), ExecRequest{Argv: []string{"sh", "-c", `cat; echo "to err $GREETING" >&2; exit 7`}, Env: map[string]string{"GREETING": "hi"}}, strings.NewReader("from stdin\n"), &stdout, &stderr)
	if err != nil || code != 7 {
		t.Fatalf("code %d, err %v", code, err)
	}
	if stdout.String() != "from stdin\n" || stderr.String() != "to err hi\n" {
		t.Fatalf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
	if code, err := client.Exec(context.Background(), ExecRequest{Argv: []string{"/no/such/command"}}, nil, nil, io.Discard); err != nil || code != 255 {
		t.Fatalf("a missing command: code %d, err %v", code, err)
	}
}

func TestExecPutsPathPrependFirst(t *testing.T) {
	client := connected(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "only-here")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho found\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if code, err := client.Exec(context.Background(), ExecRequest{Argv: []string{"only-here"}, PathPrepend: []string{dir}}, nil, &stdout, io.Discard); err != nil || code != 0 || stdout.String() != "found\n" {
		t.Fatalf("code %d, err %v, stdout %q", code, err, stdout.String())
	}
}

func TestCancellingExecStopsTheProcessGroup(t *testing.T) {
	client := connected(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "child")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.Exec(ctx, ExecRequest{Argv: []string{"sh", "-c", `(sleep 30; touch ` + marker + `) & echo started; wait`}}, nil, io.Discard, io.Discard)
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("exec did not end when cancelled")
	}
	// Nothing of the group is left to finish its work.
	time.Sleep(200 * time.Millisecond)
	out, _ := exec.Command("pgrep", "-f", "sleep 30; touch "+marker).Output()
	if strings.TrimSpace(string(out)) != "" {
		ps, _ := exec.Command("ps", "-o", "pid,ppid,pgid,stat,command", "-p", strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", ",")).Output()
		t.Log(string(ps))
		t.Fatalf("the process group survived: %s", out)
	}
}

func TestSocketsInBothDirections(t *testing.T) {
	client := connected(t)
	dir := testutil.ShortTempDir(t)
	// A server in the slot, reached from the host.
	inSlot := filepath.Join(dir, "slot.sock")
	listener, err := net.Listen("unix", inSlot)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			io.Copy(conn, conn)
			conn.Close()
		}
	}()
	stream, err := client.Dial(inSlot)
	if err != nil {
		t.Fatal(err)
	}
	stream.Write([]byte("echo"))
	stream.CloseWrite()
	if got, _ := io.ReadAll(stream); string(got) != "echo" {
		t.Fatalf("dialled %q", got)
	}
	// A socket in the slot whose connections reach the host.
	listened := filepath.Join(dir, "listen.sock")
	reached := make(chan string, 1)
	stop, err := client.Listen(listened, func(stream *slotchannel.Stream) {
		got, _ := io.ReadAll(stream)
		reached <- string(got)
		stream.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var conn net.Conn
	for range 100 {
		if conn, err = net.Dial("unix", listened); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	conn.Write([]byte("from the slot"))
	conn.(*net.UnixConn).CloseWrite()
	select {
	case got := <-reached:
		if got != "from the slot" {
			t.Fatalf("forwarded %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the connection did not reach the host")
	}
	conn.Close()
}

func TestWriteFile(t *testing.T) {
	client := connected(t)
	path := filepath.Join(t.TempDir(), "sub", "credential")
	if err := client.WriteFile(context.Background(), path, []byte("secret")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("info %v, err %v", info, err)
	}
	if err := client.WriteFile(context.Background(), "relative", []byte("x")); err == nil || !strings.Contains(err.Error(), "not absolute") {
		t.Fatalf("a relative path: %v", err)
	}
}

// hostileSlot is a client whose slot side is the test: it returns the
// client and the slot's session, to answer streams by hand.
func hostileSlot(t *testing.T) (*Client, *slotchannel.Session) {
	t.Helper()
	hostR, slotW := io.Pipe()
	slotR, hostW := io.Pipe()
	slot := slotchannel.New(slotR, slotW, slotW, false)
	client := NewClient(hostR, hostW, hostW)
	t.Cleanup(func() { client.Close(); slot.Close() })
	return client, slot
}

func TestHostRefusesForwardsItDidNotAskFor(t *testing.T) {
	client, slot := hostileSlot(t)
	for _, kind := range []string{KindForward, KindExec, KindDial} {
		stream, err := slot.Open(kind, "/host/socket")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(stream); err == nil {
			t.Fatalf("the host accepted a %s stream it never asked for", kind)
		}
	}
	select {
	case <-client.Done():
		t.Fatal("refusing a stream should not end the session")
	default:
	}
}

func TestHostRefusesMalformedExecRecords(t *testing.T) {
	for name, record := range map[string][]byte{
		"unknown type":      {9, 0, 0, 0, 0},
		"oversized output":  {recordStdout, 0, 1, 0, 1},
		"short exit status": {recordExit, 0, 0, 0, 2, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			client, slot := hostileSlot(t)
			go func() {
				stream, err := slot.Accept()
				if err != nil {
					return
				}
				stream.Write(record)
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := client.Exec(ctx, ExecRequest{Argv: []string{"true"}}, nil, io.Discard, io.Discard); err == nil || ctx.Err() != nil {
				t.Fatalf("err %v", err)
			}
		})
	}
}

// CopyIn copies what the slot lacks or holds otherwise, and leaves alone
// what it already has.
func TestCopyInSkipsWhatTheSlotHas(t *testing.T) {
	client := connected(t)
	host, slot := t.TempDir(), filepath.Join(t.TempDir(), "copy")
	write := func(dir, name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(host, "a.jsonl", "one\n")
	write(host, "sub/b.jsonl", "two\n")
	if err := client.CopyIn(t.Context(), host, slot); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, name := range []string{"a.jsonl", "sub/b.jsonl"} {
		if err := os.Chtimes(filepath.Join(slot, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	write(host, "a.jsonl", "one\nthree\n")
	if err := client.CopyIn(t.Context(), host, slot); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a.jsonl": "one\nthree\n", "sub/b.jsonl": "two\n"} {
		got, err := os.ReadFile(filepath.Join(slot, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
	if info, err := os.Stat(filepath.Join(slot, "a.jsonl")); err != nil || info.ModTime().Equal(old) {
		t.Fatalf("the changed file was not copied again: %v", err)
	}
	if info, err := os.Stat(filepath.Join(slot, "sub/b.jsonl")); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("the unchanged file was copied again: %v", err)
	}
	if err := client.CopyIn(t.Context(), filepath.Join(host, "absent"), slot); err != nil {
		t.Fatal(err)
	}
}

// A relayed runtime's host process owns the slot agent's session: when a
// forced stop terminates that process, the session ends, and the processes
// it started in the slot are stopped with it.
func TestEndingTheSessionStopsTheSlotsProcesses(t *testing.T) {
	hostR, slotW := io.Pipe()
	slotR, hostW := io.Pipe()
	session := slotchannel.New(slotR, slotW, slotW, false)
	served := make(chan error, 1)
	go func() { served <- Serve(context.Background(), session) }()
	client := NewClient(hostR, hostW, hostW)
	marker := filepath.Join(t.TempDir(), "survived")
	go func() {
		_, _ = client.Exec(context.Background(), ExecRequest{Argv: []string{"sh", "-c", `(sleep 30; touch ` + marker + `) & echo started; wait`}}, nil, io.Discard, io.Discard)
	}()
	time.Sleep(300 * time.Millisecond)
	// The host side goes away without a word, as a terminated process does.
	_ = hostW.Close()
	_ = hostR.Close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the slot agent did not stop with its session")
	}
	time.Sleep(200 * time.Millisecond)
	out, _ := exec.Command("pgrep", "-f", "sleep 30; touch "+marker).Output()
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("the slot's processes survived their session: %s", out)
	}
}
