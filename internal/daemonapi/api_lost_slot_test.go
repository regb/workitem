package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// evict ends everything in the fixture's slots, and removes them.
func (f relayedFixture) evict(t *testing.T) {
	t.Helper()
	slots, _ := filepath.Glob(filepath.Join(f.slots, "*", "root"))
	if len(slots) == 0 {
		t.Fatal("no slot to evict")
	}
	// Moved away first, a slot is gone at once though its agent still writes
	// into it; it is removed once nothing does.
	gone := t.TempDir()
	for _, root := range slots {
		slot := filepath.Dir(root)
		if err := os.Rename(slot, filepath.Join(gone, filepath.Base(slot))); err != nil {
			t.Fatal(err)
		}
	}
	for _, pid := range f.processes(t, " ") {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// TestLostSlotIsReplaced takes away the slot of a running agent, as a
// cluster evicts a pod: the agent is reported stopped, and why, and its next
// start gets a new slot from the item's branch, with its conversation, and
// is told what was lost.
func TestLostSlotIsReplaced(t *testing.T) {
	t.Parallel()
	f := newRelayedBy(t, apitest.DirectoryEphemeral, "lost")
	item := f.start(t, "Evicted")
	startAgent(t, f.Fixture, item.Id)
	f.shell(t, item.Id, "echo kept > kept.txt && git add kept.txt && git -c user.name=T -c user.email=t@example.invalid commit -qm kept && echo draft > draft.txt")
	// The end of a turn exports the slot.
	f.prompt(t, item.Id, "remember me")
	store := cloneFixture{Fixture: f.Fixture}
	eventually(t, "the export", func() bool { return strings.Contains(store.store(t, "log", "--branches", "--format=%s"), "kept") })
	agent := func() *v1.Agent {
		return call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent
	}
	claim := func() *v1.WorkspaceClaim {
		return call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item.GetCheckout().GetClaim()
	}
	first := claim()
	f.evict(t)
	eventually(t, "the agent reported stopped", func() bool { return !agent().Online })
	if reason := agent().Reason; !strings.Contains(reason, "the slot is gone: evicted by the test") {
		t.Fatalf("why it stopped: %q", reason)
	}
	// Releasing says what is the matter, and what to do.
	if _, err := f.Clients.Workspaces.ReleaseWorkspace(t.Context(), connect.NewRequest(&v1.ReleaseWorkspaceRequest{ItemId: item.Id})); err == nil || !strings.Contains(err.Error(), "evicted by the test") || !strings.Contains(err.Error(), "Start the item's agent again") {
		t.Fatalf("release: %v", err)
	}
	startAgent(t, f.Fixture, item.Id)
	if second := claim(); second == nil || second.GetPlacement().GetSlotId() == first.GetPlacement().GetSlotId() {
		t.Fatalf("claim %v after %v", second, first)
	}
	f.shell(t, item.Id, "test $(cat kept.txt) = kept && test ! -e draft.txt")
	f.prompt(t, item.Id, "again")
	var history string
	eventually(t, "the agent told", func() bool {
		var said []string
		for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item.Id}).Messages {
			said = append(said, messageText(m))
		}
		history = strings.Join(said, "\n")
		return strings.Contains(history, "was lost (evicted by the test)")
	})
	apitest.WaitIdle(t, f.Clients, item.Id)
	if !strings.Contains(history, "keeps the uncommitted changes of its last export in commit") || !strings.Contains(history, "remember me") || !strings.Contains(history, "again") || strings.Count("\n"+history, "\nwi notice: slot ") != 1 {
		t.Fatalf("history: %s", history)
	}
}

// shell runs a shell command in the item's slot, which must succeed.
func (f relayedFixture) shell(t *testing.T, item, command string) {
	t.Helper()
	job := apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: item, Command: command, TimeoutSeconds: 30}).Job)
	if job.GetCommand().GetExitCode() != 0 {
		t.Fatalf("%s: %v", command, job)
	}
}

// TestPersistentSlotIsNotReplaced keeps the claim of a slot that is missing
// though its driver says slots persist: its disk may come back.
func TestPersistentSlotIsNotReplaced(t *testing.T) {
	t.Parallel()
	f := newRelayedFixture(t, "kept")
	item := f.start(t, "Unmounted")
	f.evict(t)
	_, err := f.Clients.Workspaces.EnsureWorkspace(t.Context(), connect.NewRequest(&v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}))
	if err == nil || !strings.Contains(err.Error(), "is missing") {
		t.Fatalf("%v", err)
	}
	if call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item.GetCheckout().GetClaim() == nil {
		t.Fatal("the claim was given up")
	}
}
