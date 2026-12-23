package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// leftServerVariable makes the test binary the server an agent leaves
// running: it writes its address to the file named.
const leftServerVariable = "TEST_LEFT_SERVER"

func serveUntilKilled(file string) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err == nil {
		err = os.WriteFile(file+".new", []byte(listener.Addr().String()), 0o600)
	}
	if err == nil {
		err = os.Rename(file+".new", file)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	time.Sleep(5 * time.Minute)
	os.Exit(0)
}

// Releasing a worktree ends the server the item's agent left running in the
// background, and says so. A shell a person opened in the worktree, and
// another item's agent this one started, with a server of its own, survive.
func TestCLIReleaseEndsLeftoversEndToEnd(t *testing.T) {
	t.Run("headless release", func(t *testing.T) { testCLILeftovers(t, "headless", "release") })
	t.Run("headless shelve", func(t *testing.T) { testCLILeftovers(t, "headless", "shelve") })
	t.Run("tui close", func(t *testing.T) { testCLILeftovers(t, "tui", "close") })
}

func testCLILeftovers(t *testing.T, mode, end string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "left", "--from", f.source, "--local")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	server := filepath.Join(f.root, "left-server")
	if err := os.Symlink(self, server); err != nil {
		t.Fatal(err)
	}
	// What each agent runs: a server in the background, in a session of its
	// own through a shell that exits; the first also starts another item.
	serve := func(name string) string {
		return fmt.Sprintf("(%s=%s nohup %s >/dev/null 2>&1 </dev/null &)\n", leftServerVariable, filepath.Join(f.root, name+".address"), server)
	}
	write := func(name, script string) string {
		path := filepath.Join(f.root, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	child := write("child.sh", serve("child"))
	parent := write("parent.sh", serve("parent")+"exec wi new --title Child --start --agent-mode headless --prompt 'run command "+child+"' >"+f.root+"/child.log 2>&1\n")
	address := func(name string) string {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if data, err := os.ReadFile(filepath.Join(f.root, name+".address")); err == nil {
				return string(data)
			}
			if time.Now().After(deadline) {
				log, _ := os.ReadFile(filepath.Join(f.root, "child.log"))
				t.Fatalf("the %s agent's server did not start; its wi said: %s", name, log)
			}
		}
	}
	serving := func(address string) bool {
		connection, err := net.DialTimeout("tcp", address, time.Second)
		if err == nil {
			connection.Close()
		}
		return err == nil
	}

	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", added.Repository.Id, "--title", "Parent", "--start", "--agent-mode", mode, "--prompt", "run command "+parent)
	item := started.Item.Id
	parentServer, childServer := address("parent"), address("child")
	f.historyReady(item, 2)
	f.idle(item)
	var items v1.ListItemsResponse
	f.json(&items, "list", "--delegated-by", item)
	childItem := ""
	for _, listed := range items.Items {
		if listed.Title == "Child" {
			childItem = listed.Id
		}
	}
	if childItem == "" {
		t.Fatalf("no child item: %v", &items)
	}
	f.idle(childItem)
	var shown v1.GetItemResponse
	f.json(&shown, "show", item)

	// A person's shell in the worktree, with a job of its own.
	shell := exec.Command("/bin/sh", "-c", "sleep 300 & wait")
	shell.Env, shell.Dir = f.env, shown.Item.Checkout.Claim.Path
	shell.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	shellDone := make(chan struct{})
	go func() { _ = shell.Wait(); close(shellDone) }()
	t.Cleanup(func() { _ = syscall.Kill(-shell.Process.Pid, syscall.SIGKILL); <-shellDone })

	var out string
	switch end {
	case "release":
		f.run("agent", "runtime", "stop", "--item", item)
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			released, err := f.command("workspace", "release", item)
			if out = string(released); err == nil {
				break
			}
			if !strings.Contains(out, "still active") || time.Now().After(deadline) {
				t.Fatalf("release: %v\n%s", err, out)
			}
		}
	case "shelve":
		out = string(f.run("shelve", item))
	case "close":
		out = string(f.run("close", item, "--resolution", "completed"))
	}
	if !strings.Contains(out, "ended processes the item left running: ") {
		t.Errorf("%s did not say what it ended:\n%s", end, out)
	}
	if serving(parentServer) {
		t.Errorf("the agent's server outlived the %s", end)
	}
	select {
	case <-shellDone:
		t.Error("the person's shell was ended")
	default:
	}
	if !serving(childServer) {
		t.Error("the other item's server was ended")
	}
	if agent := f.idle(childItem); !agent.GetOnline() {
		t.Errorf("the other item's agent was ended: %v", agent)
	}
	// Its own release ends what it left.
	f.run("close", childItem, "--resolution", "completed")
	if serving(childServer) {
		t.Error("the other item's server outlived its own close")
	}
}
