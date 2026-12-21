package daemonapi_test

import (
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// A clone left clean on another branch than its item's holds commits only
// it has: releasing it copies that branch's tip into the store, pinned, as
// it does the clone's own unexported item branch, and says where they are.
// A detached HEAD is kept the same way. Uncommitted changes still refuse.
// The warm slot then serves the next item on its own branch.
func TestReleaseCloneOnAnotherBranch(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-other-branch")
	f.warmProfile(t)
	commit := func(checkout, name string) string {
		writeFile(t, filepath.Join(checkout, name), name+"\n")
		slotGit(t, checkout, "add", name)
		slotGit(t, checkout, "commit", "-q", "-m", name)
		return slotGit(t, checkout, "rev-parse", "HEAD")
	}

	first, claim := f.startOn(t, "warm", "pull request", "")
	checkout, slotID := claim.Path, claim.GetPlacement().GetSlotId()
	branchHead := f.store(t, "rev-parse", "refs/heads/"+first.Checkout.Branch)
	// The agent opens a pull request from a branch of its own, and commits
	// on its item's branch beside it without exporting.
	slotGit(t, checkout, "switch", "-q", "-c", "regb/ownership-docs")
	pr := commit(checkout, "docs.txt")
	slotGit(t, checkout, "switch", "-q", first.Checkout.Branch)
	own := commit(checkout, "own.txt")
	slotGit(t, checkout, "switch", "-q", "regb/ownership-docs")
	released := call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: first.Id})
	if released.Item.Checkout.GetClaim() != nil {
		t.Fatalf("claim kept: %v", released.Item.Checkout)
	}
	if !warned(released.Warnings, "checkout was on branch regb/ownership-docs", "refs/wi/pins/"+pr) {
		t.Fatalf("warnings = %q", released.Warnings)
	}
	if !warned(released.Warnings, first.Checkout.Branch, "was not exported", "refs/wi/pins/"+own) {
		t.Fatalf("warnings = %q", released.Warnings)
	}
	if got := f.store(t, "rev-parse", "refs/wi/pins/"+pr); got != pr {
		t.Fatalf("pin at %s, want %s", got, pr)
	}
	if content := f.store(t, "show", pr+":docs.txt"); content != "docs.txt" {
		t.Fatalf("pinned tree: %q", content)
	}
	if got := f.store(t, "rev-parse", "refs/wi/pins/"+own); got != own {
		t.Fatalf("own pin at %s, want %s", got, own)
	}
	// The item's branch did not move; the slot's refs are gone.
	if got := f.store(t, "rev-parse", "refs/heads/"+first.Checkout.Branch); got != branchHead {
		t.Fatalf("item branch moved from %s to %s", branchHead, got)
	}
	if refs := f.store(t, "for-each-ref", "refs/wi/slot/", "refs/wi/export/"); refs != "" {
		t.Fatalf("store keeps slot refs:\n%s", refs)
	}

	// The warm slot serves the next item on its own branch, clean.
	second, claim := f.startOn(t, "warm", "detached", "")
	if claim.GetPlacement().GetSlotId() != slotID || claim.Path != checkout {
		t.Fatalf("the warm slot was not reused: %v, want slot %s", claim, slotID)
	}
	if branch := slotGit(t, checkout, "symbolic-ref", "--short", "HEAD"); branch != second.Checkout.Branch {
		t.Fatalf("branch = %s, want %s", branch, second.Checkout.Branch)
	}
	if status := slotGit(t, checkout, "status", "--porcelain"); status != "" || exists(filepath.Join(checkout, "docs.txt")) || exists(filepath.Join(checkout, "own.txt")) {
		t.Fatalf("the next item's checkout holds the previous one's work:\n%s", status)
	}
	if refs := slotGit(t, checkout, "for-each-ref", "--format=%(refname)"); strings.Contains(refs, "ownership-docs") {
		t.Fatalf("the previous item's branch remains:\n%s", refs)
	}

	// A detached HEAD's commits are pinned too, on close.
	slotGit(t, checkout, "switch", "-q", "--detach")
	detached := commit(checkout, "detached.txt")
	closed := call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: second.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED})
	warnings := closed.Warnings
	if closed.Job != nil {
		warnings = append(warnings, apitest.Wait(t, f.Clients, closed.Job).Warnings...)
	}
	if !warned(warnings, "detached HEAD", "refs/wi/pins/"+detached) {
		t.Fatalf("warnings = %q", warnings)
	}
	if got := f.store(t, "rev-parse", "refs/wi/pins/"+detached); got != detached {
		t.Fatalf("pin at %s, want %s", got, detached)
	}

	// Uncommitted changes on another branch still refuse.
	third, claim := f.startOn(t, "warm", "dirty", "")
	slotGit(t, claim.Path, "switch", "-q", "-c", "regb/dirty")
	writeFile(t, filepath.Join(claim.Path, "pending.txt"), "pending\n")
	err := refused(t, connect.CodeFailedPrecondition, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: third.Id})
	if !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("release: %v", err)
	}
	err = refused(t, connect.CodeFailedPrecondition, f.Clients.Workspaces.CommitWorkspace, &v1.CommitWorkspaceRequest{ItemId: third.Id, Message: "elsewhere"})
	if !strings.Contains(err.Error(), "uncommitted changes on branch regb/dirty") || !strings.Contains(err.Error(), "git checkout "+third.Checkout.Branch) {
		t.Fatalf("commit: %v", err)
	}
}
