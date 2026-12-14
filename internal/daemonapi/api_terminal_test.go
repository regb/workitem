package daemonapi_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/apitransport"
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

// TestTerminalOpensTheUsersShellOnTheHost opens a terminal in slots that do
// not enclose their processes, as in a sandbox: a host worktree, and a
// relayed slot on the host. The shell is in the checkout, without wi's
// credentials, and owns its terminal: stty reads its size, and Ctrl-C stops
// the command in front.
func TestTerminalOpensTheUsersShellOnTheHost(t *testing.T) {
	t.Run("host worktree", func(t *testing.T) {
		f := apitest.New(t)
		repo := f.Repository(t, "host-terminal")
		item, checkout := activeItem(t, f, repo, "Host terminal")
		dir, err := filepath.EvalSymlinks(checkout.Claim.Path)
		if err != nil {
			t.Fatal(err)
		}
		text := hostShell(t, f.Clients, item.Id, true)
		if !strings.Contains(text, "in="+dir) {
			t.Fatalf("not in the checkout %s:\n%s", dir, text)
		}
	})
	t.Run("relayed slot", func(t *testing.T) {
		f := newRelayedFixture(t, "host-terminal")
		item := f.start(t, "Host terminal")
		hostShell(t, f.Clients, item.Id, false)
	})
}

// hostShell reports the shell's directory, wi's credential variables and
// the terminal's size, and exits; with interrupt, it first stops a running
// command with Ctrl-C. It returns the output, once checked.
func hostShell(t *testing.T, clients *apitransport.Clients, item string, interrupt bool) string {
	t.Helper()
	stream, err := clients.Workspaces.OpenTerminal(t.Context(), connect.NewRequest(&v1.OpenTerminalRequest{ItemId: item, Rows: 25, Columns: 90}))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if !stream.Receive() || stream.Msg().GetTerminalId() == "" {
		t.Fatalf("no terminal: %v %v", stream.Msg(), stream.Err())
	}
	id := stream.Msg().GetTerminalId()
	var mu sync.Mutex
	var output bytes.Buffer
	var exit *v1.TerminalExit
	done := make(chan struct{})
	go func() {
		defer close(done)
		for stream.Receive() {
			mu.Lock()
			output.Write(stream.Msg().GetOutput())
			if e := stream.Msg().GetExit(); e != nil {
				exit = e
			}
			mu.Unlock()
		}
	}()
	write := func(input string) {
		call(t, clients.Workspaces.WriteTerminal, &v1.WriteTerminalRequest{ItemId: item, TerminalId: id, Input: []byte(input)})
	}
	seen := func(want string) bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.Contains(output.String(), want)
	}
	waitFor := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); !seen(want); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				mu.Lock()
				defer mu.Unlock()
				t.Fatalf("output lacks %q:\n%s", want, output.String())
			}
		}
	}
	if interrupt {
		// The marker is computed, so the echoed input does not show it: once
		// it shows, sleep runs in front, and only the terminal's own session
		// lets Ctrl-C reach it.
		write("echo run$((40+2)); sleep 30; echo slept$((40+2))\n")
		waitFor("run42")
		time.Sleep(200 * time.Millisecond)
		write("\x03")
	}
	write("echo \"in=$(pwd -P)\"; echo \"cred=[$WI_ITEM_CREDENTIAL_FILE$WI_API_SOCKET]\"; stty size; exit 3\n")
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("the terminal did not end (Ctrl-C did not reach the command?):\n%s", output.String())
	}
	mu.Lock()
	defer mu.Unlock()
	text := strings.ReplaceAll(output.String(), "\r", "")
	if !strings.Contains(text, "cred=[]") || !strings.Contains(text, "25 90") || strings.Contains(text, "slept42") || exit == nil || exit.ExitCode != 3 {
		t.Fatalf("host shell (exit %v):\n%s", exit, text)
	}
	return text
}
