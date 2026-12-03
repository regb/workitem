package main

import (
	"os/exec"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func TestCLIStartRefresh(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) { testCLIStartRefresh(t, mode) })
	}
}

func testCLIStartRefresh(t *testing.T, mode string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "refresh", "--from", f.source, "--upstream", f.source, "--upstream-branch", "main")
	var created v1.CreateItemResponse
	f.json(&created, "new", "--repo", added.Repository.Id, "--title", "refresh backlog")
	cmd := exec.Command("git", "-C", f.source, "commit", "--allow-empty", "-m", "upstream advances")
	cmd.Env = f.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git: %v %s", err, out)
	}
	cmd = exec.Command("git", "-C", f.source, "rev-parse", "HEAD")
	cmd.Env = f.env
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(string(out))
	var started v1.StartItemResponse
	f.json(&started, "start", "--refresh", "--agent-mode", mode, created.Item.Id)
	if started.Item.CreatedFromCommit != created.Item.CreatedFromCommit || started.Job.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal(started.String())
	}
	f.idle(created.Item.Id)
	var events v1.ListItemEventsResponse
	f.json(&events, "events", created.Item.Id)
	if !strings.Contains(events.String(), "started_from_commit") || !strings.Contains(events.String(), head) {
		t.Fatal(events.String())
	}
	f.historyReady(created.Item.Id, 2)
	history, err := f.clients.Agents.GetHistory(t.Context(), connect.NewRequest(&v1.GetHistoryRequest{ItemId: created.Item.Id}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(history.Msg.String(), "description may describe older code") {
		t.Fatal(history.Msg.String())
	}
}
