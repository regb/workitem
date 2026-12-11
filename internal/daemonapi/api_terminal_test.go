package daemonapi_test

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// TestTerminalOpensAShellInTheSlot opens a terminal in a sandboxed slot,
// types into it, resizes it, and ends it: its output, its size and its exit
// reach the client, and only the client that opened it may write to it.
func TestTerminalOpensAShellInTheSlot(t *testing.T) {
	f := newSandboxFixture(t, "terminal", "none")
	item, _ := f.start(t, "Terminal")
	stream, err := f.Clients.Workspaces.OpenTerminal(t.Context(), connect.NewRequest(&v1.OpenTerminalRequest{ItemId: item.Id, Rows: 30, Columns: 100}))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if !stream.Receive() {
		t.Fatalf("no terminal: %v", stream.Err())
	}
	id := stream.Msg().GetTerminalId()
	if id == "" {
		t.Fatalf("first event: %v", stream.Msg())
	}
	write := func(input string, rows, columns uint32) {
		t.Helper()
		call(t, f.Clients.Workspaces.WriteTerminal, &v1.WriteTerminalRequest{ItemId: item.Id, TerminalId: id, Input: []byte(input), Rows: rows, Columns: columns})
	}
	var mu sync.Mutex
	var output bytes.Buffer
	var exit *v1.TerminalExit
	received := make(chan struct{})
	go func() {
		defer close(received)
		for stream.Receive() {
			mu.Lock()
			output.Write(stream.Msg().GetOutput())
			if e := stream.Msg().GetExit(); e != nil {
				exit = e
			}
			mu.Unlock()
		}
	}()
	seen := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.ReplaceAll(output.String(), "\r", "")
	}
	waitFor := func(want string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !strings.Contains(seen(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("output lacks %q:\n%s", want, seen())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	write("echo \"in=$(pwd -P)\"; stty size\n", 0, 0)
	waitFor("in=" + f.slots)
	waitFor("30 100")
	write("", 40, 120)
	write("stty size; exit 7\n", 0, 0)
	waitFor("40 120")
	select {
	case <-received:
	case <-time.After(30 * time.Second):
		t.Fatalf("the terminal did not end:\n%s", seen())
	}
	text := seen()
	if exit == nil || exit.ExitCode != 7 || exit.Error != "" {
		t.Fatalf("exit %v:\n%s", exit, text)
	}
	_, err = f.Clients.Workspaces.WriteTerminal(t.Context(), connect.NewRequest(&v1.WriteTerminalRequest{ItemId: item.Id, TerminalId: id, Input: []byte("x")}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("writing to an ended terminal: %v", err)
	}
}

// TestTerminalRefusesHostSlots refuses a terminal in a slot that does not
// enclose its processes: it would be a shell with the user's powers.
func TestTerminalRefusesHostSlots(t *testing.T) {
	f := newRelayedFixture(t, "host-terminal")
	item := f.start(t, "Host terminal")
	stream, err := f.Clients.Workspaces.OpenTerminal(t.Context(), connect.NewRequest(&v1.OpenTerminalRequest{ItemId: item.Id}))
	if err == nil {
		defer stream.Close()
		for stream.Receive() {
		}
		err = stream.Err()
	}
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("a terminal on the host: %v", err)
	}
}
