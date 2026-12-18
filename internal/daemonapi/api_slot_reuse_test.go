package daemonapi_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/types/known/structpb"
)

// storeDir is the fixture's owned store.
func (f cloneFixture) storeDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(f.Root, "data", "wi", "repositories")
	stores, _ := filepath.Glob(filepath.Join(root, "*", "git"))
	if len(stores) == 0 {
		stores, _ = filepath.Glob(filepath.Join(root, "*"))
	}
	if len(stores) != 1 {
		t.Fatalf("stores: %v", stores)
	}
	return stores[0]
}

// commitToStore commits files on the store's main branch, as a merge would.
func (f cloneFixture) commitToStore(t *testing.T, files map[string]string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	gitIn(t, "-C", filepath.Dir(work), "clone", "-q", f.storeDir(t), work)
	for name, content := range files {
		writeFile(t, filepath.Join(work, name), content)
	}
	gitIn(t, "-C", work, "add", "-A")
	gitIn(t, "-C", work, "commit", "-q", "-m", "configure")
	gitIn(t, "-C", work, "push", "-q", "origin", "HEAD:main")
}

func (f cloneFixture) warmProfile(t *testing.T) {
	t.Helper()
	settings, _ := structpb.NewStruct(map[string]any{"dir": f.slots})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "warm", Driver: "directory", CheckoutMode: "clone", Config: settings}})
}

func (f cloneFixture) startOn(t *testing.T, profile, title, environment string) (*v1.Item, *v1.WorkspaceClaim) {
	t.Helper()
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: f.repo, Title: title, PlacementProfile: profile, Environment: environment}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	claim := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	return item, claim
}

func (f cloneFixture) release(t *testing.T, item string) {
	t.Helper()
	call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: item})
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// A released clone slot of a reusing profile serves the next item of its
// pool: what lives outside the checkout (a cache in the slot) stays; the
// checkout holds nothing untracked but the repository's keep paths; nothing
// of the previous item's Git state (refs, configuration, hooks) remains or
// runs, nor its conversation copy or runtime files.
func TestWarmCloneSlotServesTheNextItemClean(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "warm-clone")
	f.warmProfile(t)
	f.commitToStore(t, map[string]string{
		".gitignore":      "node_modules/\nbuild/\n",
		".config/wi.toml": "[workspace]\nkeep = [\"node_modules\"]\n",
		"src/main.txt":    "main\n",
	})
	first, claim := f.startOn(t, "warm", "first", "")
	if claim.Reuse != nil {
		t.Fatalf("a new slot reports a reuse: %v", claim.Reuse)
	}
	checkout := claim.Path
	root := filepath.Dir(checkout)
	slotID := claim.GetPlacement().GetSlotId()

	// The first item's agent works: kept and unkept ignored files, a cache
	// outside the checkout, a conversation copy and a runtime directory,
	// and Git state that would run its code in the next item's Git.
	writeFile(t, filepath.Join(checkout, "node_modules", "pkg", "index.js"), "kept\n")
	writeFile(t, filepath.Join(checkout, "build", "out.bin"), "stale\n")
	writeFile(t, filepath.Join(root, "home", ".cache", "tool", "blob"), "cache\n")
	writeFile(t, filepath.Join(root, "conversation", "session.jsonl"), "secret\n")
	writeFile(t, filepath.Join(root, "r", "abcd", "credential"), "token\n")
	planted := filepath.Join(root, "planted")
	for _, hook := range []string{"post-checkout", "pre-commit", "reference-transaction"} {
		writeFile(t, filepath.Join(checkout, ".git", "hooks", hook), "#!/bin/sh\necho hook >> "+planted+"\n")
		if err := os.Chmod(filepath.Join(checkout, ".git", "hooks", hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	slotGit(t, checkout, "config", "core.fsmonitor", "echo fsmonitor >> "+planted+"; false")
	slotGit(t, checkout, "config", "alias.status", "!echo alias >> "+planted)
	slotGit(t, checkout, "config", "wi.leftover", "first")
	slotGit(t, checkout, "branch", "first-scratch")
	f.release(t, first.Id)
	if !exists(checkout) || !exists(filepath.Join(root, ".wi-released")) || exists(filepath.Join(root, "conversation")) {
		t.Fatal("the released slot was not parked")
	}
	if err := os.Remove(planted); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}

	second, claim := f.startOn(t, "warm", "second", "")
	if claim.GetPlacement().GetSlotId() != slotID || claim.Path != checkout {
		t.Fatalf("the warm slot was not reused: %v, want slot %s", claim, slotID)
	}
	if claim.Reuse == nil || claim.Reuse.RemovedCount != 1 || !slices.Equal(claim.Reuse.Removed, []string{"build/"}) || !slices.Equal(claim.Reuse.Kept, []string{"node_modules"}) {
		t.Fatalf("reuse = %v", claim.Reuse)
	}
	if !exists(filepath.Join(checkout, "node_modules", "pkg", "index.js")) || exists(filepath.Join(checkout, "build")) {
		t.Fatal("the checkout was not cleaned but its keep paths")
	}
	if !exists(filepath.Join(root, "home", ".cache", "tool", "blob")) {
		t.Fatal("the slot's cache outside the checkout was removed")
	}
	for _, gone := range []string{"conversation", "r"} {
		if exists(filepath.Join(root, gone)) {
			t.Fatalf("%s of the previous item remains", gone)
		}
	}
	if branch := slotGit(t, checkout, "symbolic-ref", "--short", "HEAD"); branch != second.Checkout.Branch {
		t.Fatalf("branch = %s, want %s", branch, second.Checkout.Branch)
	}
	if refs := slotGit(t, checkout, "for-each-ref", "--format=%(refname)"); strings.Contains(refs, "first") {
		t.Fatalf("the previous item's refs remain:\n%s", refs)
	}
	if config := slotGit(t, checkout, "config", "--local", "--list"); strings.Contains(config, "fsmonitor") || strings.Contains(config, "alias") || strings.Contains(config, "leftover") {
		t.Fatalf("the previous item's configuration remains:\n%s", config)
	}
	if hooks, _ := os.ReadDir(filepath.Join(checkout, ".git", "hooks")); len(hooks) != 0 {
		t.Fatalf("hooks remain: %v", hooks)
	}
	// wi's own Git in the slot runs no hook or fsmonitor of the previous
	// item: commit, export and release work and plant nothing.
	writeFile(t, filepath.Join(checkout, "src", "main.txt"), "second\n")
	call(t, f.Clients.Workspaces.CommitWorkspace, &v1.CommitWorkspaceRequest{ItemId: second.Id, Message: "second"})
	f.release(t, second.Id)
	if exists(planted) {
		data, _ := os.ReadFile(planted)
		t.Fatalf("the previous item's Git code ran: %s", data)
	}
	// A slot left without a clean release (here: its marker gone, as after a
	// forced close) is destroyed, not reused.
	if err := os.Remove(filepath.Join(root, ".wi-released")); err != nil {
		t.Fatal(err)
	}
	_, claim = f.startOn(t, "warm", "third", "")
	if claim.GetPlacement().GetSlotId() == slotID || claim.Reuse != nil {
		t.Fatalf("an unreleased slot was reused: %v", claim)
	}
	if exists(checkout) {
		t.Fatal("the unreleased slot was not destroyed")
	}
}

// A warm slot serves only items of its environment, at the revision it
// ran with.
func TestWarmSlotKeepsToItsEnvironment(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "warm-env")
	f.warmProfile(t)
	call(t, f.Clients.Repositories.PutEnvironment, &v1.PutEnvironmentRequest{RepositoryId: f.repo, Name: "prod", Create: true})
	held, claim := f.startOn(t, "warm", "with prod", "prod")
	prodSlot := claim.GetPlacement().GetSlotId()
	f.release(t, held.Id)
	plain, claim := f.startOn(t, "warm", "without", "")
	if claim.GetPlacement().GetSlotId() == prodSlot {
		t.Fatal("a slot that ran with an environment served an item without it")
	}
	f.release(t, plain.Id)
	again, claim := f.startOn(t, "warm", "with prod again", "prod")
	if claim.GetPlacement().GetSlotId() != prodSlot {
		t.Fatalf("the environment's warm slot was not reused: %s, want %s", claim.GetPlacement().GetSlotId(), prodSlot)
	}
	f.release(t, again.Id)
	// Collection keeps warm slots, unless their profile is named.
	apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CollectSlots, &v1.CollectSlotsRequest{}).Job)
	if !exists(filepath.Join(f.slots, prodSlot)) {
		t.Fatal("collection destroyed a warm slot")
	}
	apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CollectSlots, &v1.CollectSlotsRequest{Profile: "warm"}).Job)
	if exists(filepath.Join(f.slots, prodSlot)) {
		t.Fatal("collection of the profile kept a warm slot")
	}
}

// A shared worktree's driver slot follows its worktree: kept at release and
// taken again with it.
func TestWarmWorktreeDriverSlotFollowsItsWorktree(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "warm-tree")
	settings, _ := structpb.NewStruct(map[string]any{"dir": f.slots})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "tree", Driver: "directory", CheckoutMode: "worktree", Config: settings}})
	first, claim := f.startOn(t, "tree", "first", "")
	slotID, worktree := claim.GetPlacement().GetSlotId(), claim.Path
	root := filepath.Join(f.slots, slotID, "root")
	writeFile(t, filepath.Join(root, "conversation", "copy"), "first\n")
	f.release(t, first.Id)
	if !exists(filepath.Join(root, ".wi-released")) || exists(filepath.Join(root, "conversation")) {
		t.Fatal("the worktree's driver slot was not parked")
	}
	_, claim = f.startOn(t, "tree", "second", "")
	if claim.Path != worktree || claim.GetPlacement().GetSlotId() != slotID || claim.Reuse == nil {
		t.Fatalf("the warm worktree and its driver slot were not reused: %v", claim)
	}
	if exists(filepath.Join(root, ".wi-released")) || !exists(filepath.Join(root, ".wi-claim")) {
		t.Fatal("the driver slot was not taken")
	}
}
