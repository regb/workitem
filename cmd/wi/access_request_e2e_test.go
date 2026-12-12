package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// Access an agent is refused is its item's action: wi list marks it, wi show
// names the grant, it survives a daemon restart, and granting clears it.
func TestCLIAccessRequestActionSurvivesRestart(t *testing.T) {
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "test", "--from", f.source, "--local")
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", added.Repository.Id, "--title", "Asker", "--start", "--agent-mode", "headless", "--prompt", "prepare work")
	item := started.Item.Id
	var wanted v1.CreateItemResponse
	f.json(&wanted, "new", "--repo", added.Repository.Id, "--title", "Wanted")
	f.idle(item)
	f.run("attention", "read", item)
	credentials, _ := filepath.Glob(filepath.Join(f.root, "state", "wi", "*", "items", item, "runtimes", "*", "credential"))
	if len(credentials) != 1 {
		t.Fatalf("agent credentials: %v", credentials)
	}
	cmd := exec.Command(f.wi, "show", wanted.Item.Id)
	cmd.Env = append(append([]string{}, f.env...), "WI_ITEM_CREDENTIAL_FILE="+credentials[0])
	cmd.Dir = f.root
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "needs view") {
		t.Fatalf("the agent was not refused: %v %s", err, out)
	}
	check := func(when string) {
		t.Helper()
		var shown v1.GetItemResponse
		f.json(&shown, "show", item)
		access := 0
		for _, action := range shown.Observation.Actions {
			if action.Kind == v1.PendingActionKind_PENDING_ACTION_KIND_ACCESS && action.Ref == wanted.Item.Id && action.AccessLevel == v1.AccessLevel_ACCESS_LEVEL_VIEW {
				access++
			}
		}
		if access != 1 || !shown.Observation.NeedsAttention {
			t.Fatalf("%s: %s", when, shown.Observation.String())
		}
		if out := string(f.run("list")); !strings.Contains(out, "access request") {
			t.Fatalf("%s: %s", when, out)
		}
		if out := string(f.run("show", item)); !strings.Contains(out, "wi access grant --item "+item+" --on "+wanted.Item.Id+" --level view") {
			t.Fatalf("%s: %s", when, out)
		}
	}
	check("refused")
	f.run("daemon", "stop")
	f.run("daemon", "start")
	check("after a restart")
	f.run("access", "grant", "--item", item, "--on", wanted.Item.Id, "--level", "view", "--for", "1h")
	var shown v1.GetItemResponse
	f.json(&shown, "show", item)
	for _, action := range shown.Observation.Actions {
		if action.Kind == v1.PendingActionKind_PENDING_ACTION_KIND_ACCESS {
			t.Fatalf("a granted request is still an action: %s", shown.Observation.String())
		}
	}
	if out := string(f.run("access", "requests")); !strings.Contains(out, "No access requests.") {
		t.Fatal(out)
	}
}
