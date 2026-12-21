package daemonapi_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// warned reports whether a warning contains every part.
func warned(warnings []string, parts ...string) bool {
	return slices.ContainsFunc(warnings, func(w string) bool {
		for _, part := range parts {
			if !strings.Contains(w, part) {
				return false
			}
		}
		return true
	})
}

// commitIn commits a new file in a checkout and returns the commit.
func commitIn(t *testing.T, checkout, name string) string {
	t.Helper()
	writeFile(t, filepath.Join(checkout, name), name+"\n")
	git(t, checkout, "add", name)
	git(t, checkout, "commit", "-q", "-m", name)
	return git(t, checkout, "rev-parse", "HEAD")
}

// A worktree left clean on another branch than its item's, as a GitHub pull
// request flow leaves it, is released, shelved and closed as usual: its
// branch keeps its commits, and a warning names it. A detached HEAD no ref
// reaches is kept under a private ref of the item. Uncommitted changes
// still refuse. The warm slot then serves the next item on its own branch.
func TestReleaseWorktreeOnAnotherBranch(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "other-branch")
	var slots []string

	t.Run("release", func(t *testing.T) {
		item, checkout := activeItem(t, f, repo, "release")
		path := checkout.Claim.Path
		git(t, path, "switch", "-q", "-c", "regb/ownership-docs")
		commit := commitIn(t, path, "docs.txt")
		released := call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: item.Id})
		if !warned(released.Warnings, "checkout was on regb/ownership-docs", checkout.Branch, "its commits stay on that branch") {
			t.Fatalf("warnings = %q", released.Warnings)
		}
		if released.Item.Checkout.GetClaim() != nil {
			t.Fatalf("claim kept: %v", released.Item.Checkout)
		}
		if got := git(t, path, "rev-parse", "refs/heads/regb/ownership-docs"); got != commit {
			t.Fatalf("branch at %s, want %s", got, commit)
		}
		slots = append(slots, path)
	})

	t.Run("shelve", func(t *testing.T) {
		item, checkout := activeItem(t, f, repo, "shelve")
		path := checkout.Claim.Path
		git(t, path, "switch", "-q", "-c", "regb/shelved")
		commitIn(t, path, "shelved.txt")
		shelved := call(t, f.Clients.Lifecycle.ShelveItem, &v1.ShelveItemRequest{ItemId: item.Id})
		warnings := shelved.Warnings
		if shelved.Job != nil {
			warnings = append(warnings, apitest.Wait(t, f.Clients, shelved.Job).Warnings...)
		}
		got := lifecycleItem(t, f, item.Id).Item
		if got.State != v1.ItemState_ITEM_STATE_BACKLOG || got.Checkout.GetClaim() != nil {
			t.Fatalf("shelved: %v", got)
		}
		if !warned(warnings, "checkout was on regb/shelved") {
			t.Fatalf("warnings = %q", warnings)
		}
		slots = append(slots, path)
	})

	t.Run("close with a detached HEAD no ref reaches", func(t *testing.T) {
		item, checkout := activeItem(t, f, repo, "detached")
		path := checkout.Claim.Path
		git(t, path, "switch", "-q", "--detach")
		commit := commitIn(t, path, "detached.txt")
		closed := call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED})
		warnings := closed.Warnings
		if closed.Job != nil {
			warnings = append(warnings, apitest.Wait(t, f.Clients, closed.Job).Warnings...)
		}
		if got := lifecycleItem(t, f, item.Id).Item; got.State != v1.ItemState_ITEM_STATE_CLOSED {
			t.Fatalf("closed: %v", got)
		}
		kept := "refs/wi/kept/" + item.Id + "/" + commit
		if !warned(warnings, "detached HEAD", kept) {
			t.Fatalf("warnings = %q", warnings)
		}
		if got := git(t, path, "rev-parse", kept); got != commit {
			t.Fatalf("kept ref at %s, want %s", got, commit)
		}
		slots = append(slots, path)
	})

	t.Run("close with a detached HEAD on a branch", func(t *testing.T) {
		item, checkout := activeItem(t, f, repo, "detached on main")
		path := checkout.Claim.Path
		git(t, path, "switch", "-q", "--detach", "main")
		closed := call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED})
		warnings := closed.Warnings
		if closed.Job != nil {
			warnings = append(warnings, apitest.Wait(t, f.Clients, closed.Job).Warnings...)
		}
		if !warned(warnings, "detached HEAD", "on existing refs") {
			t.Fatalf("warnings = %q", warnings)
		}
		if refs := git(t, path, "for-each-ref", "refs/wi/kept/"+item.Id); refs != "" {
			t.Fatalf("kept a reachable commit:\n%s", refs)
		}
		slots = append(slots, path)
	})

	t.Run("the next claim of a warm slot is on its own branch", func(t *testing.T) {
		item, checkout := activeItem(t, f, repo, "next")
		t.Logf("next claim: %s", item.Id)
		path := checkout.Claim.Path
		if !slices.Contains(slots, path) {
			t.Fatalf("claim %s took no warm slot of %q", path, slots)
		}
		if branch := git(t, path, "branch", "--show-current"); branch != checkout.Branch {
			t.Fatalf("warm slot on %q, want %s", branch, checkout.Branch)
		}
		if status := git(t, path, "status", "--porcelain"); status != "" {
			t.Fatalf("warm slot not clean:\n%s", status)
		}
		for _, name := range []string{"docs.txt", "shelved.txt", "detached.txt"} {
			if _, err := os.Stat(filepath.Join(path, name)); !os.IsNotExist(err) {
				t.Fatalf("%s of another branch is in the next item's checkout: %v", name, err)
			}
		}
		call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: item.Id})
	})

	t.Run("uncommitted changes on another branch still refuse", func(t *testing.T) {
		item, checkout := activeItem(t, f, repo, "dirty")
		path := checkout.Claim.Path
		git(t, path, "switch", "-q", "-c", "regb/dirty")
		writeFile(t, filepath.Join(path, "pending.txt"), "pending\n")
		git(t, path, "add", "pending.txt")
		err := refused(t, connect.CodeFailedPrecondition, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: item.Id})
		if !strings.Contains(err.Error(), "uncommitted changes") {
			t.Fatalf("release: %v", err)
		}
		closeWith := func(commit bool) error {
			closed, err := f.Clients.Lifecycle.CloseItem(t.Context(), connect.NewRequest(&v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED, CommitChanges: commit, Force: commit}))
			if err == nil && closed.Msg.Job != nil {
				if job := apitest.WaitDone(t, f.Clients, closed.Msg.Job); job.State != v1.JobState_JOB_STATE_SUCCEEDED {
					err = &jobError{job.Error}
				}
			}
			return err
		}
		if err := closeWith(false); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
			t.Fatalf("close: %v", err)
		}
		// Closing may commit uncommitted changes, but only to the item's
		// branch.
		if err := closeWith(true); err == nil || !strings.Contains(err.Error(), "uncommitted changes on branch regb/dirty") || !strings.Contains(err.Error(), "git checkout "+checkout.Branch) {
			t.Fatalf("close committing changes: %v", err)
		}
		got := lifecycleItem(t, f, item.Id).Item
		if got.State != v1.ItemState_ITEM_STATE_ACTIVE || got.Checkout.GetClaim() == nil {
			t.Fatalf("refused close changed the item: %v", got)
		}
		if branch := git(t, path, "branch", "--show-current"); branch != "regb/dirty" || git(t, path, "status", "--porcelain") == "" {
			t.Fatal("the refused close touched the checkout")
		}
	})
}

type jobError struct{ message string }

func (e *jobError) Error() string { return e.message }
