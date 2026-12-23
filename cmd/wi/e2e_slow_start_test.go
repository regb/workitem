package main

import (
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// A slow start delivers its first message. One that fails, because its driver
// exits or its process is killed, fails at once and keeps the message, across
// a daemon restart too, and resuming the item delivers it once.
func TestCLISlowAndFailedStarts(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) { testCLISlowAndFailedStarts(t, mode) })
	}
}

func testCLISlowAndFailedStarts(t *testing.T, mode string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "test", "--from", f.source, "--local")
	prompts := func(item string) []string {
		t.Helper()
		var out []string
		for _, message := range apitest.WaitHistory(t, f.clients, item, 2) {
			if message.Role == v1.MessageRole_MESSAGE_ROLE_USER {
				text := ""
				for _, part := range message.Parts {
					text += part.GetText()
				}
				out = append(out, text)
			}
		}
		return out
	}
	var slow v1.CreateAndStartItemResponse
	f.json(&slow, "new", "--repo", added.Repository.Id, "--title", "Slow", "--model", "test/slow-start:1500ms", "--start", "--agent-mode", mode, "--prompt", "first")
	f.idle(slow.Item.Id)
	if got := prompts(slow.Item.Id); !slices.Equal(got, []string{"first"}) {
		t.Fatalf("a slow start delivered %q", got)
	}

	began := time.Now()
	out, err := f.command("new", "--repo", added.Repository.Id, "--title", "Exits", "--model", "test/exit-launch", "--start", "--agent-mode", mode, "--prompt", "kept")
	if err == nil || !strings.Contains(string(out), "kept the message") || time.Since(began) > 20*time.Second {
		t.Fatalf("a driver that exits: %v after %s\n%s", err, time.Since(began), out)
	}
	items, err := f.clients.Items.ListItems(t.Context(), connect.NewRequest(&v1.ListItemsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	item := ""
	for _, row := range items.Msg.Items {
		if row.Title == "Exits" {
			item = row.Id
		}
	}
	held := func() {
		t.Helper()
		var status v1.GetAgentResponse
		f.json(&status, "agent", "status", item)
		if queued := status.Agent.Queued; len(queued) != 1 || queued[0].Text != "kept" {
			t.Fatalf("held: %v", queued)
		}
	}
	held()
	f.run("daemon", "stop")
	f.run("daemon", "start")
	held()

	// The runtime's process is killed while its driver starts.
	f.run("agent", "settings", "set", "--item", item, "--model", "test/slow-start:60s")
	failed := make(chan error, 1)
	go func() {
		_, err := f.command("resume", item, "--agent-mode", mode, "--no-attach")
		failed <- err
	}()
	killed := false
	for deadline := time.Now().Add(apitest.AgentWait); !killed && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		out, _ := exec.Command("pgrep", "-f", "agent exec --item "+item).Output()
		for _, field := range strings.Fields(string(out)) {
			// Its driver, a child waiting in the launch, shows it is under way.
			if exec.Command("pgrep", "-P", field).Run() == nil {
				pid := 0
				for _, digit := range field {
					pid = pid*10 + int(digit-'0')
				}
				killed = syscall.Kill(-pid, syscall.SIGKILL) == nil
			}
		}
	}
	if !killed {
		t.Fatal("the runtime's process did not start")
	}
	select {
	case err := <-failed:
		if err == nil {
			t.Fatal("the start of a killed agent succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the start of a killed agent did not fail promptly")
	}
	held()

	f.run("agent", "settings", "set", "--item", item, "--model", "test/model")
	f.run("resume", item, "--agent-mode", mode, "--no-attach")
	f.historyReady(item, 2)
	f.idle(item)
	if got := prompts(item); !slices.Equal(got, []string{"kept"}) {
		t.Fatalf("resuming delivered %q", got)
	}
	var status v1.GetAgentResponse
	f.json(&status, "agent", "status", item)
	if len(status.Agent.Queued) != 0 {
		t.Fatalf("still held: %v", status.Agent.Queued)
	}
}
