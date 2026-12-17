package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
)

type worktreeStore struct {
	recordingStore
	dir string
}

func (s *worktreeStore) WorktreesDir() string { return s.dir }

// A warm worktree slot is cleaned for its next item: on the item's branch,
// with nothing untracked left, ignored files included, but the paths the
// repository keeps; the claim records what was removed.
func TestWarmWorktreeSlotIsCleanedButForKeptPaths(t *testing.T) {
	ctx := t.Context()
	repo := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(repo, "init", "-q", "-b", "main")
	run(repo, "config", "user.name", "Test")
	run(repo, "config", "user.email", "test@example.test")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules/\ntarget/\n.env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", ".gitignore")
	run(repo, "commit", "-q", "-m", "initial")
	start := run(repo, "rev-parse", "HEAD")
	var keep []string
	s := New(&worktreeStore{dir: t.TempDir()}, gitpkg.New("git"), nil, nil, nil, nil, nil).WithKeepPaths(func(context.Context, model.Manifest) ([]string, error) { return keep, nil })
	item := func(id string) model.Manifest {
		return model.Manifest{ID: id, Repository: model.Repository{ID: "repo", RootAtCreation: filepath.Join(repo, ".git"), CreatedFromCommit: start}, Checkout: model.Checkout{Specification: model.CheckoutSpecification{Kind: model.WorkspaceKindManagedSlot, Branch: "wi/" + id}}}
	}
	first, err := s.hostPool().assignSlot(ctx, item("first"))
	if err != nil {
		t.Fatal(err)
	}
	slot := first.Manifest.Checkout.Claim.Path
	if first.Manifest.Checkout.Claim.Reuse != nil {
		t.Fatalf("a new slot reports a reuse: %+v", first.Manifest.Checkout.Claim.Reuse)
	}
	for _, name := range []string{"node_modules/pkg/index.js", "target/debug/app", ".env", "deep/notes.txt"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(slot, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(slot, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// deep/ is untracked and not ignored: the slot is dirty, and skipped.
	if second, err := s.hostPool().assignSlot(ctx, item("dirty")); err != nil || second.Manifest.Checkout.Claim.Path == slot {
		t.Fatalf("a dirty slot was reused: %+v %v", second, err)
	}
	if err := os.RemoveAll(filepath.Join(slot, "deep")); err != nil {
		t.Fatal(err)
	}
	keep = []string{"node_modules"}
	second, err := s.hostPool().assignSlot(ctx, item("second"))
	if err != nil {
		t.Fatal(err)
	}
	claim := second.Manifest.Checkout.Claim
	if claim.Path != slot {
		t.Fatalf("the warm slot was not reused: %s, want %s", claim.Path, slot)
	}
	if branch := run(slot, "branch", "--show-current"); branch != "wi/second" {
		t.Fatalf("branch = %s", branch)
	}
	if _, err := os.Stat(filepath.Join(slot, "node_modules/pkg/index.js")); err != nil {
		t.Fatalf("kept path removed: %v", err)
	}
	for _, name := range []string{"target", ".env"} {
		if _, err := os.Stat(filepath.Join(slot, name)); !os.IsNotExist(err) {
			t.Fatalf("%s survived the cleaning: %v", name, err)
		}
	}
	if claim.Reuse == nil || claim.Reuse.RemovedCount != 2 || !slices.Contains(claim.Reuse.Removed, "target/") || !slices.Contains(claim.Reuse.Removed, ".env") || !slices.Equal(claim.Reuse.Kept, []string{"node_modules"}) {
		t.Fatalf("reuse = %+v", claim.Reuse)
	}
	if !slices.ContainsFunc(second.Warnings, func(w string) bool {
		return strings.Contains(w, "removed untracked") && strings.Contains(w, "kept node_modules")
	}) {
		t.Fatalf("warnings = %q", second.Warnings)
	}
}
