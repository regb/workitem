package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/app/contract"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
)

// The checkout exists only behind Exec. Neither identity path is usable by
// host filesystem or Git adapters.
type executionOnlySlot struct {
	Slot
	requests []ExecRequest
}

func (*executionOnlySlot) Path() string     { return "/inside/slot/project" }
func (*executionOnlySlot) HostPath() string { return "" }
func (s *executionOnlySlot) Exec(ctx context.Context, req ExecRequest) (int, error) {
	s.requests = append(s.requests, req)
	return s.Slot.Exec(ctx, req)
}

func TestGitOperationsUseSlotExecution(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "-q", "--allow-empty", "-m", "initial")
	m := model.Manifest{ID: "item", Checkout: model.Checkout{Claim: &model.WorkspaceClaim{ID: "claim", Generation: 1, Path: root}}}
	host, err := NewSlots(gitpkg.New("git"), func(context.Context, contract.ResolveOptions) (model.Manifest, error) { return m, nil }).Slot(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	slot := &executionOnlySlot{Slot: host}
	g := GitOperations(slot)
	head, err := g.Head(t.Context())
	if err != nil || len(head) != 40 {
		t.Fatal(head, err)
	}
	if branch, err := g.CurrentBranch(t.Context()); err != nil || branch != "main" {
		t.Fatal(branch, err)
	}
	if err := g.EnsureClean(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := g.EnsureNoOperationInProgress(t.Context(), "merge"); err != nil {
		t.Fatal(err)
	}
	if err := g.EnsureNoUnmerged(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := g.UpdateIndexRefresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := g.ReadTreeMergeUpdate(t.Context(), head, head); err != nil {
		t.Fatal(err)
	}
	if err := g.Rebase(t.Context(), head); err != nil {
		t.Fatal(err)
	}
	if resolved, err := g.ReviewResolve(t.Context(), "HEAD"); err != nil || resolved != head {
		t.Fatal(resolved, err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.txt"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if paths, err := g.UntrackedFiles(t.Context()); err != nil || !slices.Contains(paths, "new.txt") {
		t.Fatal(paths, err)
	}
	if paths, err := g.StatusPaths(t.Context()); err != nil || !slices.Contains(paths, "new.txt") {
		t.Fatal(paths, err)
	}
	if status, err := g.StatusPorcelain(t.Context()); err != nil || !strings.Contains(status, "new.txt") {
		t.Fatal(status, err)
	}
	if paths, truncated, err := g.ReviewFiles(t.Context(), head, head); err != nil || truncated || len(paths) != 1 || paths[0].Path != "new.txt" || paths[0].Change != "added" {
		t.Fatal(paths, truncated, err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored.txt\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ignored.txt"), []byte("ignored"), 0600); err != nil {
		t.Fatal(err)
	}
	if paths, err := g.IgnoredPaths(t.Context()); err != nil || !slices.Contains(paths, "ignored.txt") {
		t.Fatal(paths, err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "MERGE_HEAD"), []byte(head), 0600); err != nil {
		t.Fatal(err)
	}
	if err := g.EnsureNoOperationInProgress(t.Context(), "merge"); err == nil || !strings.Contains(err.Error(), "MERGE_HEAD") {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, ".git", "MERGE_HEAD")); err != nil {
		t.Fatal(err)
	}
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.test")
	if commit, err := g.CommitAll(t.Context(), "checkpoint", "new.txt"); err != nil || len(commit) != 40 || commit == head {
		t.Fatal(commit, err)
	}
	if paths, err := g.StatusPaths(t.Context()); err != nil || len(paths) != 1 || paths[0] != "new.txt" {
		t.Fatal(paths, err)
	}
	for _, req := range slot.requests {
		if slices.Contains(req.Argv, "-C") || req.Directory != "" {
			t.Fatalf("host directory leaked into Exec: %+v", req)
		}
	}
}

// Checkout Git helpers run in the slot root; a command naming another
// directory fails rather than silently running there.
func TestGitOperationsRefuseAnotherDirectory(t *testing.T) {
	slot := &executionOnlySlot{}
	g := GitOperations(slot)
	if _, err := g.client.Head(t.Context(), "/elsewhere"); err == nil || !strings.Contains(err.Error(), "other than the slot root") {
		t.Fatalf("another directory: %v", err)
	}
	if len(slot.requests) != 0 {
		t.Fatalf("ran %v", slot.requests)
	}
}
