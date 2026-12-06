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

// floodingSlot prints without end on every command, as a slot that
// replaced its git might.
type floodingSlot struct{ Slot }

func (floodingSlot) Exec(ctx context.Context, req ExecRequest) (int, error) {
	chunk := []byte(strings.Repeat("x", 64<<10))
	for ctx.Err() == nil {
		if _, err := req.Stdout.Write(chunk); err != nil {
			return 1, err
		}
	}
	return 1, ctx.Err()
}

// Checkout Git output from a slot other than the host's is bounded: the
// command is stopped at the bound and fails, nothing past it is kept.
// Listings of the checkout have a higher bound than other commands.
func TestGitOperationsBoundSlotOutput(t *testing.T) {
	savedOutput, savedListing := MaxSlotGitOutput, MaxSlotGitListing
	MaxSlotGitOutput, MaxSlotGitListing = 1<<20, 2<<20
	defer func() { MaxSlotGitOutput, MaxSlotGitListing = savedOutput, savedListing }()
	_, err := GitOperations(floodingSlot{}).ListFiles(t.Context())
	if err == nil || !strings.Contains(err.Error(), "git ls-files in slot: output exceeds 2097152 bytes") {
		t.Fatal(err)
	}
	if _, err := GitOperations(floodingSlot{}).StatusPorcelain(t.Context()); err == nil || !strings.Contains(err.Error(), "exceeds 2097152") {
		t.Fatal(err)
	}
	if _, err := GitOperations(floodingSlot{}).CurrentBranch(t.Context()); err == nil || !strings.Contains(err.Error(), "exceeds 1048576") {
		t.Fatal(err)
	}
	for args, want := range map[string]string{"ls-files -z": "ls-files", "-c core.quotepath=off status --porcelain": "status", "--no-pager -C . rev-parse HEAD": "rev-parse", "": ""} {
		if got := gitSubcommand(strings.Fields(args)); got != want {
			t.Errorf("%q: %q", args, got)
		}
	}
	if savedOutput >= savedListing || savedOutput > 4<<20 {
		t.Fatalf("defaults: output %d, listing %d", savedOutput, savedListing)
	}
}

// A clone claim's refs are dropped only when the item's branch contains
// the slot's last export: they alone hold commits the fence kept out.
func TestDropCloneRefsKeepsAnExportTheBranchLacks(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store.git")
	run := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", store}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", store).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	tree := run("", "mktree")
	base := run("base", "commit-tree", tree)
	fenced := run("fenced", "commit-tree", tree, "-p", base)
	merged := run("merged", "commit-tree", tree, "-p", base)
	run("", "update-ref", "refs/heads/item", merged)
	refs := gitpkg.SlotNamespace("01ITEM", 1)
	run("", "update-ref", refs.Head(), fenced)
	m := model.Manifest{ID: "01ITEM", Repository: model.Repository{CurrentRoot: store}, Checkout: model.Checkout{Specification: model.CheckoutSpecification{Branch: "item"}}}
	s := &Service{git: gitpkg.New("git")}
	claim := model.WorkspaceClaim{Generation: 1}
	if err := s.dropCloneRefs(t.Context(), m, claim); err == nil {
		t.Fatal("dropped the refs of an export the branch lacks")
	}
	if run("", "rev-parse", refs.Head()) != fenced {
		t.Fatal("the fenced export's ref is gone")
	}
	run("", "update-ref", "refs/heads/item", run("both", "commit-tree", tree, "-p", merged, "-p", fenced))
	if err := s.dropCloneRefs(t.Context(), m, claim); err != nil {
		t.Fatal(err)
	}
	if listed := run("", "for-each-ref", refs.Prefix+"/"); listed != "" {
		t.Fatal(listed)
	}
}
