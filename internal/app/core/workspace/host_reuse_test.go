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
	for _, name := range []string{"node_modules/pkg/index.js", "target/debug/app", ".env", "generated.txt"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(slot, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(slot, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A change to a tracked file is someone's work: the slot is skipped.
	if err := os.WriteFile(filepath.Join(slot, ".gitignore"), []byte("edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if dirty, err := s.hostPool().assignSlot(ctx, item("dirty")); err != nil || dirty.Manifest.Checkout.Claim.Path == slot {
		t.Fatalf("a dirty slot was reused: %+v %v", dirty, err)
	}
	run(slot, "checkout", "--", ".gitignore")
	// The next item's branch tracks generated.txt, which the previous item
	// left untracked in the slot: cleaning first lets the switch proceed.
	run(repo, "branch", "wi/second", start)
	tracked := t.TempDir()
	run(repo, "worktree", "add", "-q", tracked, "wi/second")
	if err := os.WriteFile(filepath.Join(tracked, "generated.txt"), []byte("tracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(tracked, "add", "generated.txt")
	run(tracked, "commit", "-q", "-m", "track generated.txt")
	run(repo, "worktree", "remove", tracked)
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
	if data, err := os.ReadFile(filepath.Join(slot, "generated.txt")); err != nil || string(data) != "tracked\n" {
		t.Fatalf("generated.txt is not the branch's: %q %v", data, err)
	}
	if claim.Reuse == nil || claim.Reuse.RemovedCount != 3 || !slices.Contains(claim.Reuse.Removed, "target/") || !slices.Contains(claim.Reuse.Removed, ".env") || !slices.Contains(claim.Reuse.Removed, "generated.txt") || !slices.Equal(claim.Reuse.Kept, []string{"node_modules"}) {
		t.Fatalf("reuse = %+v", claim.Reuse)
	}
	if !slices.ContainsFunc(second.Warnings, func(w string) bool {
		return strings.Contains(w, "removed untracked") && strings.Contains(w, "kept node_modules")
	}) {
		t.Fatalf("warnings = %q", second.Warnings)
	}
}

// An item that asked for a fresh slot gets a new worktree even when a warm
// one is free; destroying a worktree slot removes it and its records, kept
// paths included.
func TestFreshWorktreeSlotAndDestroy(t *testing.T) {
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
	run(repo, "commit", "-q", "--allow-empty", "-m", "initial", "--author", "Test <test@example.test>")
	start := run(repo, "rev-parse", "HEAD")
	s := New(&worktreeStore{dir: t.TempDir()}, gitpkg.New("git"), nil, nil, nil, nil, nil)
	item := func(id string, fresh bool) model.Manifest {
		return model.Manifest{ID: id, Repository: model.Repository{ID: "repo", RootAtCreation: filepath.Join(repo, ".git"), CreatedFromCommit: start}, Checkout: model.Checkout{Specification: model.CheckoutSpecification{Kind: model.WorkspaceKindManagedSlot, Branch: "wi/" + id, FreshSlot: fresh}}}
	}
	first, err := s.hostPool().assignSlot(ctx, item("first", false))
	if err != nil {
		t.Fatal(err)
	}
	warm := first.Manifest.Checkout.Claim.Path
	fresh, err := s.hostPool().assignSlot(ctx, item("fresh", true))
	if err != nil {
		t.Fatal(err)
	}
	path := fresh.Manifest.Checkout.Claim.Path
	if path == warm || fresh.Manifest.Checkout.Claim.Reuse != nil {
		t.Fatalf("a fresh-slot item took the warm slot %s", warm)
	}
	if err := os.MkdirAll(filepath.Join(path, "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.hostPool().destroyWorktree(ctx, fresh.Manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("the destroyed slot remains: %v", err)
	}
	if list := run(repo, "worktree", "list", "--porcelain"); strings.Contains(list, "/"+filepath.Base(path)+"\n") {
		t.Fatalf("the store still records the destroyed worktree:\n%s", list)
	}
	if _, err := os.Lstat(warm); err != nil {
		t.Fatalf("the warm slot went too: %v", err)
	}
}
