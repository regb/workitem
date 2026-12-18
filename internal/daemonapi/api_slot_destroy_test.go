package daemonapi_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/slotdriver"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"google.golang.org/protobuf/types/known/structpb"
)

// An item created for a fresh slot never takes a warm one, and its slot is
// destroyed at release rather than kept for another item. Other items of
// the profile keep reusing the pool.
func TestFreshSlotIsNeverShared(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "fresh-slot")
	f.warmProfile(t)
	first, claim := f.startOn(t, "warm", "pooled", "")
	warm := claim.GetPlacement().GetSlotId()
	f.release(t, first.Id)

	fresh := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: f.repo, Title: "fresh", PlacementProfile: "warm", FreshSlot: true}).Item
	if !fresh.Checkout.GetFreshSlot() {
		t.Fatalf("the item does not record its fresh slot: %v", fresh.Checkout)
	}
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: fresh.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	claim = call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: fresh.Id, SkipSetup: true}).Checkout.Claim
	own := claim.GetPlacement().GetSlotId()
	if own == warm || claim.Reuse != nil {
		t.Fatalf("a fresh-slot item took a warm slot: %v", claim)
	}
	released := call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: fresh.Id})
	if exists(filepath.Join(f.slots, own)) {
		t.Fatal("the fresh slot was kept at release")
	}
	if !slices.ContainsFunc(released.Warnings, func(w string) bool { return strings.Contains(w, "destroyed slot "+own) }) {
		t.Fatalf("release did not report the destroy: %v", released.Warnings)
	}
	if !exists(filepath.Join(f.slots, warm)) {
		t.Fatal("the pool's warm slot went with the fresh one")
	}
	// Its next claim is fresh again: the choice is the item's.
	claim = call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: fresh.Id, SkipSetup: true}).Checkout.Claim
	if id := claim.GetPlacement().GetSlotId(); id == warm || id == own || claim.Reuse != nil {
		t.Fatalf("a later claim of the fresh-slot item reused a slot: %v", claim)
	}
	call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: fresh.Id})
	_, claim = f.startOn(t, "warm", "pooled again", "")
	if claim.GetPlacement().GetSlotId() != warm {
		t.Fatalf("the pool's warm slot was not reused: %v", claim)
	}
}

// Releasing with destroy keeps the slot's uncommitted work on the item's
// branch, then destroys the slot; the item's next claim gets a new one.
func TestReleaseDestroyKeepsWorkAndDestroysCloneSlot(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "destroy-clone")
	f.warmProfile(t)
	item, claim := f.startOn(t, "warm", "destroyed", "")
	slot := claim.GetPlacement().GetSlotId()
	writeFile(t, filepath.Join(claim.Path, "work.txt"), "unsaved\n")
	refused(t, connect.CodeFailedPrecondition, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: item.Id})
	released := call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: item.Id, Destroy: true})
	if exists(filepath.Join(f.slots, slot)) {
		t.Fatal("the slot was kept")
	}
	if released.Item.Checkout.Claim != nil {
		t.Fatalf("the claim was not released: %v", released.Item.Checkout)
	}
	if got := f.store(t, "show", "refs/heads/"+item.Checkout.Branch+":work.txt"); got != "unsaved" {
		t.Fatalf("the uncommitted work was not kept: %q", got)
	}
	claim = call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	if claim.GetPlacement().GetSlotId() == slot || claim.Reuse != nil || !exists(filepath.Join(claim.Path, "work.txt")) {
		t.Fatalf("the next claim did not get a new slot with the work: %v", claim)
	}
	// Close with destroy does the same at the end of the item.
	writeFile(t, filepath.Join(claim.Path, "more.txt"), "more\n")
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED, Destroy: true}).Job)
	if exists(filepath.Join(f.slots, claim.GetPlacement().GetSlotId())) {
		t.Fatal("close with destroy kept the slot")
	}
	if got := f.store(t, "show", "refs/heads/"+item.Checkout.Branch+":more.txt"); got != "more" {
		t.Fatalf("close did not keep the work: %q", got)
	}
}

// A worktree slot destroyed with uncommitted changes keeps them on the
// item's branch; the directory goes with its untracked and ignored files,
// and the next claim adds a new worktree.
func TestReleaseDestroyRemovesWorktreeSlot(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "destroy-worktree")
	f.commitToStore(t, map[string]string{".gitignore": "node_modules/\n", ".config/wi.toml": "[workspace]\nkeep = [\"node_modules\"]\n"})
	item, claim := f.startOn(t, "", "local", "")
	path := claim.Path
	writeFile(t, filepath.Join(path, "work.txt"), "unsaved\n")
	writeFile(t, filepath.Join(path, "node_modules", "kept.js"), "kept\n")
	call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: item.Id, Destroy: true})
	if exists(path) {
		t.Fatal("the worktree slot was kept")
	}
	if got := f.store(t, "show", "refs/heads/"+item.Checkout.Branch+":work.txt"); got != "unsaved" {
		t.Fatalf("the uncommitted work was not kept: %q", got)
	}
	if worktrees := f.store(t, "worktree", "list", "--porcelain"); strings.Contains(worktrees, "/"+filepath.Base(path)+"\n") {
		t.Fatalf("the store still records the worktree:\n%s", worktrees)
	}
	claim = call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	if claim.Reuse != nil || exists(filepath.Join(claim.Path, "node_modules")) || !exists(filepath.Join(claim.Path, "work.txt")) {
		t.Fatalf("the next claim did not get a new worktree with the work: %v", claim)
	}
	// Shelving with destroy does the same.
	writeFile(t, filepath.Join(claim.Path, "shelved.txt"), "shelved\n")
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.ShelveItem, &v1.ShelveItemRequest{ItemId: item.Id, Destroy: true}).Job)
	if exists(claim.Path) {
		t.Fatal("shelve with destroy kept the worktree")
	}
	if got := f.store(t, "show", "refs/heads/"+item.Checkout.Branch+":shelved.txt"); got != "shelved" {
		t.Fatalf("shelve did not keep the work: %q", got)
	}
}

// Collection without a profile keeps warm slots and destroys orphans; with
// a profile it destroys that profile's warm slots, of one repository when
// named, and nothing else.
func TestCollectKeepsWarmSlotsUnlessTheirProfileIsNamed(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "collect-warm")
	f.warmProfile(t)
	other := filepath.Join(filepath.Dir(f.slots), "other")
	settings, _ := structpb.NewStruct(map[string]any{"dir": other})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "other", Driver: "directory", CheckoutMode: "clone", Config: settings}})
	a, claim := f.startOn(t, "warm", "warm", "")
	warm := claim.GetPlacement().GetSlotId()
	f.release(t, a.Id)
	b, claim := f.startOn(t, "other", "other", "")
	otherSlot := claim.GetPlacement().GetSlotId()
	f.release(t, b.Id)
	worktreeItem, claim := f.startOn(t, "", "local", "")
	worktree := claim.Path
	f.release(t, worktreeItem.Id)

	profiles, err := f.Core().Database().PlacementProfiles()
	if err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(map[string]string{"dir": f.slots})
	client := slotdriver.Client{Driver: "directory", Path: apitest.Command(t, "./internal/apitest/directory"), Config: config}
	orphan, err := client.Create(t.Context(), slotprotocol.CreateRequest{SlotID: "wi-orphan", Owner: profiles.Owner})
	if err != nil {
		t.Fatal(err)
	}
	collect := func(request *v1.CollectSlotsRequest) []string {
		t.Helper()
		return apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CollectSlots, request).Job).GetCollectSlots().GetDestroyed()
	}
	if got := collect(&v1.CollectSlotsRequest{}); !slices.Equal(got, []string{orphan.SlotID}) {
		t.Fatalf("collect destroyed %v, want only the orphan", got)
	}
	for _, kept := range []string{filepath.Join(f.slots, warm), filepath.Join(other, otherSlot), worktree} {
		if !exists(kept) {
			t.Fatalf("collect destroyed the warm slot %s", kept)
		}
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Placements.CollectSlots, &v1.CollectSlotsRequest{RepositoryId: f.repo})
	refused(t, connect.CodeNotFound, f.Clients.Placements.CollectSlots, &v1.CollectSlotsRequest{Profile: "missing"})
	elsewhere := f.Repository(t, "collect-elsewhere")
	if got := collect(&v1.CollectSlotsRequest{Profile: "warm", RepositoryId: elsewhere}); len(got) != 0 {
		t.Fatalf("collect for another repository destroyed %v", got)
	}
	if got := collect(&v1.CollectSlotsRequest{Profile: "warm", RepositoryId: f.repo}); !slices.Equal(got, []string{warm}) || exists(filepath.Join(f.slots, warm)) {
		t.Fatalf("collect --profile warm destroyed %v, want %s", got, warm)
	}
	if !exists(filepath.Join(other, otherSlot)) || !exists(worktree) {
		t.Fatal("collect --profile warm destroyed another profile's slot")
	}
	if got := collect(&v1.CollectSlotsRequest{Profile: "local", RepositoryId: f.repo}); len(got) != 1 || exists(worktree) {
		t.Fatalf("collect --profile local destroyed %v; worktree %s left: %t", got, worktree, exists(worktree))
	}
	if got := collect(&v1.CollectSlotsRequest{Profile: "other"}); !slices.Equal(got, []string{otherSlot}) {
		t.Fatalf("collect --profile other destroyed %v", got)
	}
	// The pool starts again from nothing: the next claim makes a new slot.
	_, claim = f.startOn(t, "warm", "after", "")
	if claim.GetPlacement().GetSlotId() == warm || claim.Reuse != nil {
		t.Fatalf("a collected slot was reused: %v", claim)
	}
}
