package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/apperr"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/repofiles"
)

func TestHostSlotCheckoutExchangeAndPreparation(t *testing.T) {
	ctx := t.Context()
	repo, checkout, files := t.TempDir(), filepath.Join(t.TempDir(), "slot-0001"), t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	run("init", "-q", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.test")
	run("commit", "-q", "--allow-empty", "-m", "initial")
	run("worktree", "add", "-b", "wi/item", checkout)
	claim := &model.WorkspaceClaim{ID: "claim", Generation: 1, Path: checkout}
	m := model.Manifest{ID: "item", Repository: model.Repository{RootAtCreation: filepath.Join(repo, ".git")}, Checkout: model.Checkout{Claim: claim, Specification: model.CheckoutSpecification{Branch: "wi/item"}}}
	current := m
	git := gitpkg.New("git")
	slots := NewSlots(git, func(context.Context, contract.ResolveOptions) (model.Manifest, error) { return current, nil }).WithSnapshotGit(git).WithRepositoryFiles(repofiles.CopyInto)
	slot, err := slots.Slot(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := slot.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := slot.Export(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := slot.Import(ctx); err != nil {
		t.Fatal(err)
	}
	if branch, err := GitOperations(slot).CurrentBranch(ctx); err != nil || branch != "wi/item" {
		t.Fatal(branch, err)
	}
	head, branch, status, err := slot.Snapshot(ctx)
	if err != nil || head == "" || branch != "wi/item" || status != "" {
		t.Fatal(head, branch, status, err)
	}
	if err := GitOperations(slot).EnsureClean(ctx); err != nil {
		t.Fatal(err)
	}
	if err := GitOperations(slot).EnsureNoOperationInProgress(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if err := GitOperations(slot).EnsureNoUnmerged(ctx); err != nil {
		t.Fatal(err)
	}
	if err := slot.MarkSetup(ctx); err != nil {
		t.Fatal(err)
	}
	if previous, err := slot.SetupClaim(ctx); err != nil || previous != claim.ID {
		t.Fatal(previous, err)
	}
	if _, err := repofiles.Put(files, "config.txt", []byte("config")); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	if _, err := slot.CopyRepositoryFiles(ctx, files, nil, &log); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(filepath.Join(checkout, "config.txt")); err != nil || string(content) != "config" {
		t.Fatal(string(content), err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "attached.txt"), []byte("attachment"), 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("attachment"))
	if same, err := slot.AttachedCopyMatches(ctx, "attached.txt", 10, hex.EncodeToString(sum[:])); err != nil || !same {
		t.Fatal(same, err)
	}
	if err := slot.RemoveAttachedCopy(ctx, "attached.txt"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := slot.CaptureReviewSnapshot(ctx)
	if err != nil || snapshot.Commit == "" || snapshot.Head == "" || snapshot.Branch != "wi/item" {
		t.Fatal(snapshot, err)
	}
	if paths, err := GitOperations(slot).StatusPaths(ctx); err != nil || len(paths) == 0 {
		t.Fatal(paths, err)
	}
	if err := GitOperations(slot).UpdateIndexRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := GitOperations(slot).ReadTreeMergeUpdate(ctx, head, head); err != nil {
		t.Fatal(err)
	}
	excluded, err := slot.CaptureReviewSnapshot(ctx, "config.txt")
	if err != nil || len(excluded.Excluded) != 1 || excluded.Excluded[0].Path != "config.txt" || excluded.Excluded[0].Reason != "item attachment" {
		t.Fatal(excluded, err)
	}
	current.Checkout.Claim = nil
	for name, mutate := range map[string]func() error{
		"export":       func() error { _, err := slot.Export(ctx); return err },
		"import":       func() error { _, err := slot.Import(ctx); return err },
		"marker":       func() error { return slot.MarkSetup(ctx) },
		"remove":       func() error { return slot.RemoveAttachedCopy(ctx, "config.txt") },
		"copy":         func() error { _, err := slot.CopyRepositoryFiles(ctx, files, nil, &log); return err },
		"capture":      func() error { _, err := slot.CaptureReviewSnapshot(ctx); return err },
		"rebase":       func() error { return GitOperations(slot).Rebase(ctx, head) },
		"refresh":      func() error { return GitOperations(slot).UpdateIndexRefresh(ctx) },
		"merge update": func() error { return GitOperations(slot).ReadTreeMergeUpdate(ctx, head, head) },
	} {
		t.Run(name, func(t *testing.T) {
			if err := mutate(); !errors.Is(err, apperr.Stale) {
				t.Fatalf("stale claim: %v", err)
			}
		})
	}
}
