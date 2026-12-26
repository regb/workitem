package daemonapi_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/types/known/structpb"
)

// move moves item to a placement and waits for the job, which must succeed.
func (f relayedFixture) move(t *testing.T, item, placement string) *v1.Job {
	t.Helper()
	// The agent hears of the commands run in its checkout, and answers: the
	// move is refused until it has.
	for deadline := time.Now().Add(apitest.AgentWait); ; time.Sleep(20 * time.Millisecond) {
		moved, err := f.Clients.Lifecycle.MoveItem(t.Context(), connect.NewRequest(&v1.MoveItemRequest{ItemId: item, PlacementProfile: placement}))
		if err == nil {
			job := apitest.WaitDone(t, f.Clients, moved.Msg.Job)
			if job.State == v1.JobState_JOB_STATE_SUCCEEDED {
				return job
			}
			err = errors.New(job.GetError())
		}
		if !strings.Contains(err.Error(), "busy") || time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

func (f relayedFixture) placed(t *testing.T, item string) *v1.Checkout {
	t.Helper()
	return call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item}).Item.GetCheckout()
}

// TestMoveItemKeepsItsWork moves an item from a host worktree to a slot
// that shares nothing with the host and back: its commits, uncommitted
// changes and conversation go along, and its agent runs again.
func TestMoveItemKeepsItsWork(t *testing.T) {
	t.Parallel()
	f := newRelayedFixture(t, "move")
	item, _ := activeItem(t, f.Fixture, f.repo, "Travels")
	startAgent(t, f.Fixture, item.Id)
	f.prompt(t, item.Id, "remember me")
	const uncommitted = `git status --porcelain | sort | tr '\n' '|'`
	f.shell(t, item.Id, `printf 'one\n' > kept.txt; echo x > gone.txt; echo '*.ignored' > .gitignore; git add -A; git -c user.name=T -c user.email=t@example.invalid commit -qm kept
echo two >> kept.txt; rm gone.txt; mkdir dir; echo draft > dir/draft.txt; printf '#!/bin/sh\n' > run; chmod +x run; echo i > a.ignored
dd if=/dev/zero of=large bs=1048576 count=9 2>/dev/null`)
	check := `test "$(` + uncommitted + `)" = " D gone.txt| M kept.txt|?? dir/|?? large|?? run|" && test "$(tail -1 kept.txt)" = two && test -x run && test "$(cat dir/draft.txt)" = draft && test "$(wc -c < large | tr -d ' ')" = 9437184 && test "$(git log -1 --format=%s)" = kept && test ! -e a.ignored`
	f.move(t, item.Id, "relayed")
	if at := f.placed(t, item.Id); at.Executor != "relayed" || at.GetClaim().GetPlacement().GetTransport() != "relayed" {
		t.Fatalf("placed at %v", at)
	}
	apitest.WaitIdle(t, f.Clients, item.Id)
	f.shell(t, item.Id, check)
	f.prompt(t, item.Id, "run command env")
	if env := lastAnswer(t, f.Fixture, item.Id); !strings.Contains(env, "PLACED=by-profile") {
		t.Fatalf("the agent does not run in the new slot:\n%s", env)
	}
	f.shell(t, item.Id, "echo three >> kept.txt && git -c user.name=T -c user.email=t@example.invalid commit -qm away --allow-empty")
	f.move(t, item.Id, "local")
	if at := f.placed(t, item.Id); at.Executor != "local" || at.GetClaim() == nil || at.GetClaim().GetPlacement().GetTransport() == "relayed" {
		t.Fatalf("placed at %v", at)
	}
	apitest.WaitIdle(t, f.Clients, item.Id)
	f.shell(t, item.Id, strings.NewReplacer("= two", "= three", "= kept", "= away").Replace(check))
	f.prompt(t, item.Id, "home again")
	var said strings.Builder
	for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item.Id}).Messages {
		said.WriteString(messageText(m) + "\n")
	}
	for _, want := range []string{"remember me", "run command env", "home again"} {
		if !strings.Contains(said.String(), want) {
			t.Fatalf("the conversation lacks %q:\n%s", want, said.String())
		}
	}
	store := cloneFixture{Fixture: f.Fixture}
	if refs := store.store(t, "for-each-ref", "refs/wi/moved"); strings.TrimSpace(refs) != "" {
		t.Fatalf("left %s", refs)
	}
}

// TestMoveItemGoesBackFromABrokenPlacement moves an item to a placement
// whose slots cannot be made: the move fails, and moving back restores
// everything.
func TestMoveItemGoesBackFromABrokenPlacement(t *testing.T) {
	t.Parallel()
	f := newRelayedFixture(t, "moveback")
	settings, _ := structpb.NewStruct(map[string]any{"dir": "/dev/null/nowhere"})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "broken", Driver: "directory", CheckoutMode: "clone", Config: settings}})
	item, _ := activeItem(t, f.Fixture, f.repo, "Returns")
	f.shell(t, item.Id, "echo draft > draft.txt")
	job := apitest.WaitDone(t, f.Clients, call(t, f.Clients.Lifecycle.MoveItem, &v1.MoveItemRequest{ItemId: item.Id, PlacementProfile: "broken"}).Job)
	if job.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(job.GetError(), "move it back to local") {
		t.Fatalf("job %v", job)
	}
	f.move(t, item.Id, "local")
	f.shell(t, item.Id, "test $(cat draft.txt) = draft")
}

// TestMoveItemKeepsChangesThatNoLongerApply has the item's branch change
// under an interrupted move: the changes are kept, and the job says where.
func TestMoveItemKeepsChangesThatNoLongerApply(t *testing.T) {
	t.Parallel()
	f := newRelayedFixture(t, "moveconflict")
	settings, _ := structpb.NewStruct(map[string]any{"dir": "/dev/null/nowhere"})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "broken", Driver: "directory", CheckoutMode: "clone", Config: settings}})
	item, checkout := activeItem(t, f.Fixture, f.repo, "Conflicts")
	f.shell(t, item.Id, `commit() { git add -A && git -c user.name=T -c user.email=t@example.invalid commit -qm "$1"; }
echo one > file && commit one && git switch -qc side && echo theirs > file && commit theirs && git switch -q - && echo mine > file && echo new > new.txt`)
	job := apitest.WaitDone(t, f.Clients, call(t, f.Clients.Lifecycle.MoveItem, &v1.MoveItemRequest{ItemId: item.Id, PlacementProfile: "broken"}).Job)
	if job.State != v1.JobState_JOB_STATE_FAILED {
		t.Fatalf("job %v", job)
	}
	store := cloneFixture{Fixture: f.Fixture}
	store.store(t, "update-ref", "refs/heads/"+checkout.Branch, "refs/heads/side")
	warnings := strings.Join(f.move(t, item.Id, "local").Warnings, "\n")
	_, after, found := strings.Cut(warnings, "kept in the store under refs/wi/pins/")
	if !found {
		t.Fatalf("warnings: %s", warnings)
	}
	if kept := store.store(t, "show", after[:40]+":file"); strings.TrimSpace(kept) != "mine" {
		t.Fatalf("kept %q", kept)
	}
	f.shell(t, item.Id, `test -z "$(git status --porcelain)" && test $(cat file) = theirs`)
}

// TestMoveItemRefusals covers what a move does not do.
func TestMoveItemRefusals(t *testing.T) {
	t.Parallel()
	f := newRelayedFixture(t, "refuse")
	item, _ := activeItem(t, f.Fixture, f.repo, "Stays")
	refused := func(what string, code connect.Code, request *v1.MoveItemRequest) {
		t.Helper()
		request.ItemId = item.Id
		if _, err := f.Clients.Lifecycle.MoveItem(t.Context(), connect.NewRequest(request)); connect.CodeOf(err) != code {
			t.Errorf("%s: %v", what, err)
		}
	}
	refused("no placement", connect.CodeInvalidArgument, &v1.MoveItemRequest{})
	refused("unknown placement", connect.CodeNotFound, &v1.MoveItemRequest{PlacementProfile: "nowhere"})
	refused("same placement", connect.CodeFailedPrecondition, &v1.MoveItemRequest{PlacementProfile: "local"})
	// A checkout on another branch stays, with its changes.
	f.shell(t, item.Id, "git switch -qc other && echo draft > draft.txt")
	job := apitest.WaitDone(t, f.Clients, call(t, f.Clients.Lifecycle.MoveItem, &v1.MoveItemRequest{ItemId: item.Id, PlacementProfile: "relayed"}).Job)
	if job.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(job.GetError(), "not the item's branch") {
		t.Fatalf("job %v", job)
	}
	f.shell(t, item.Id, "test $(cat draft.txt) = draft")
	if at := f.placed(t, item.Id); at.Executor != "local" || at.Claim == nil {
		t.Fatalf("placed at %v", at)
	}
	// An item not started yet only takes the placement.
	waiting := newItem(t, f.Fixture, f.repo, "Waits")
	f.move(t, waiting.Id, "relayed")
	if at := f.placed(t, waiting.Id); at.Executor != "relayed" || at.Claim != nil {
		t.Fatalf("placed at %v", at)
	}
	if slots, _ := filepath.Glob(filepath.Join(f.slots, "*", "root")); len(slots) != 0 {
		t.Fatalf("slots %v", slots)
	}
}

// TestForcedMoveLeavesALostSlot moves an item off a slot that is gone, with
// its work as of the slot's last export.
func TestForcedMoveLeavesALostSlot(t *testing.T) {
	t.Parallel()
	f := newRelayedBy(t, apitest.DirectoryEphemeral, "movelost")
	item := f.start(t, "Rescued")
	startAgent(t, f.Fixture, item.Id)
	f.shell(t, item.Id, "echo draft > draft.txt")
	f.prompt(t, item.Id, "remember me")
	store := cloneFixture{Fixture: f.Fixture}
	eventually(t, "the export", func() bool {
		ref := strings.Fields(store.store(t, "for-each-ref", "--format=%(refname)", "refs/wi/slot/"+item.Id+"/*/snapshot"))
		return len(ref) == 1 && strings.Contains(store.store(t, "ls-tree", "--name-only", ref[0]), "draft.txt")
	})
	f.evict(t)
	eventually(t, "the agent reported stopped", func() bool {
		return !call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent.Online
	})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.MoveItem, &v1.MoveItemRequest{ItemId: item.Id, PlacementProfile: "local", Force: true}).Job)
	f.shell(t, item.Id, "test $(cat draft.txt) = draft")
}
