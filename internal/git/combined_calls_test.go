package git_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gitpkg "github.com/regb/workitem/internal/git"
)

// countingClient runs Git as usual and counts the commands it starts. With
// refuse, a command whose arguments it matches fails without running.
func countingClient(calls *int, refuse func([]string) bool) gitpkg.Client {
	client := gitpkg.New("git")
	client.RunCommand = func(_ context.Context, cmd *exec.Cmd) error {
		*calls++
		if refuse != nil && refuse(cmd.Args[1:]) {
			return errors.New("refused by test")
		}
		return cmd.Run()
	}
	return client
}

func countArg(args []string, arg string) int {
	n := 0
	for _, a := range args {
		if a == arg {
			n++
		}
	}
	return n
}

func TestOperationMarkersAreAskedOnceAndPerWorktree(t *testing.T) {
	ctx := context.Background()
	repo := setupRepo(t)
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-b", "feature", linked)
	calls := 0
	client := countingClient(&calls, nil)
	if err := client.EnsureNoOperationInProgress(ctx, linked, "merge"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("six markers took %d Git calls, want 1", calls)
	}

	// The linked worktree's markers live in its own Git directory, not the
	// main checkout's.
	ownGitDir := runGitOutput(t, linked, "rev-parse", "--absolute-git-dir")
	if err := os.WriteFile(filepath.Join(ownGitDir, "REVERT_HEAD"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := client.EnsureNoOperationInProgress(ctx, linked, "merge")
	if err == nil || err.Error() != "cannot merge while Git operation marker REVERT_HEAD exists" {
		t.Fatalf("linked worktree marker: %v", err)
	}
	if err := client.EnsureNoOperationInProgress(ctx, repo, "merge"); err != nil {
		t.Fatalf("main checkout sees the linked worktree's marker: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".git", "rebase-merge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureNoOperationInProgress(ctx, repo, "merge"); err == nil || !strings.Contains(err.Error(), "marker rebase-merge exists") {
		t.Fatalf("main checkout marker: %v", err)
	}
	if err := client.EnsureNoOperationInProgress(ctx, linked, "merge"); err == nil || !strings.Contains(err.Error(), "marker REVERT_HEAD exists") {
		t.Fatalf("linked worktree sees another marker first: %v", err)
	}

	// When the combined call fails, each marker is asked alone, as before.
	calls = 0
	single := countingClient(&calls, func(args []string) bool { return countArg(args, "--git-path") > 1 })
	if err := single.EnsureNoOperationInProgress(ctx, linked, "merge"); err == nil || err.Error() != "cannot merge while Git operation marker REVERT_HEAD exists" {
		t.Fatalf("fallback: %v", err)
	}
	if calls != 1+5 {
		t.Fatalf("fallback took %d calls, want the refused one and one per marker up to REVERT_HEAD", calls)
	}
}

func TestOperationMarkerErrorsKeepTheirWording(t *testing.T) {
	notRepo := t.TempDir()
	err := gitpkg.New("git").EnsureNoOperationInProgress(context.Background(), notRepo, "merge")
	if err == nil || !strings.HasPrefix(err.Error(), "git rev-parse --git-path rebase-merge: ") {
		t.Fatalf("error outside a repository: %v", err)
	}
}

func TestBranchUpstreamWithoutTrackingAsksOnce(t *testing.T) {
	ctx := context.Background()
	repo := setupRepo(t)
	branch := runGitOutput(t, repo, "branch", "--show-current")
	calls := 0
	client := countingClient(&calls, nil)
	up, err := client.BranchUpstream(ctx, repo, branch)
	if err != nil || up != nil {
		t.Fatalf("up=%+v err=%v", up, err)
	}
	if calls != 1 {
		t.Fatalf("lookup took %d Git calls, want 1", calls)
	}

	// The branch name is matched literally: another branch whose name its
	// dots would match as a pattern does not count.
	runGit(t, repo, "config", "branch.aXb.remote", "origin")
	runGit(t, repo, "config", "branch.aXb.merge", "refs/heads/main")
	if up, err := client.BranchUpstream(ctx, repo, "a.b"); err != nil || up != nil {
		t.Fatalf("a.b matched aXb: up=%+v err=%v", up, err)
	}

	runGit(t, repo, "config", "--add", "branch.a.b.remote", "one")
	runGit(t, repo, "config", "--add", "branch.a.b.remote", "two")
	_, err = client.BranchUpstream(ctx, repo, "a.b")
	if err == nil || err.Error() != "Git tracking key branch.a.b.remote must have one nonempty value" {
		t.Fatalf("repeated key: %v", err)
	}
	runGit(t, repo, "config", "--unset-all", "branch.a.b.remote")
	runGit(t, repo, "config", "branch.a.b.merge", "refs/heads/main")
	if _, err := client.BranchUpstream(ctx, repo, "a.b"); err == nil || !strings.Contains(err.Error(), "incomplete Git tracking for a.b") {
		t.Fatalf("merge without remote: %v", err)
	}

	// When the combined call fails, each key is asked alone, with its errors.
	calls = 0
	single := countingClient(&calls, func(args []string) bool { return countArg(args, "--get-regexp") > 0 })
	if up, err := single.BranchUpstream(ctx, repo, branch); err != nil || up != nil {
		t.Fatalf("fallback: up=%+v err=%v", up, err)
	}
	if calls != 3 {
		t.Fatalf("fallback took %d calls, want the refused one and one per key", calls)
	}
}

func TestReviewHeadBranchMatchesSeparateCalls(t *testing.T) {
	ctx := context.Background()
	repo := setupRepo(t)
	branch := runGitOutput(t, repo, "branch", "--show-current")
	head := runGitOutput(t, repo, "rev-parse", "HEAD")
	calls := 0
	client := countingClient(&calls, nil)
	// A file named like the revision does not make it ambiguous.
	writeRepoFile(t, repo, "HEAD", "not a revision\n")
	gotHead, gotBranch, err := client.ReviewHeadBranch(ctx, repo)
	if err != nil || gotHead != head || gotBranch != branch {
		t.Fatalf("attached: head=%q branch=%q err=%v", gotHead, gotBranch, err)
	}
	if calls != 1 {
		t.Fatalf("attached took %d Git calls, want 1", calls)
	}

	runGit(t, repo, "checkout", "--detach")
	if gotHead, gotBranch, err := client.ReviewHeadBranch(ctx, repo); err != nil || gotHead != head || gotBranch != "" {
		t.Fatalf("detached: head=%q branch=%q err=%v", gotHead, gotBranch, err)
	}

	runGit(t, repo, "checkout", "--orphan", "unborn")
	_, _, err = client.ReviewHeadBranch(ctx, repo)
	_, want := client.ReviewResolve(ctx, repo, "HEAD")
	if err == nil || want == nil || err.Error() != want.Error() {
		t.Fatalf("unborn: err=%v, want %v", err, want)
	}
}

// loggingGit is a Git executable that records each call, one line each, for
// commands that start Git without the client's RunCommand.
func loggingGit(t *testing.T) (string, func() int) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := filepath.Join(dir, "git")
	body := "#!/bin/sh\necho >> '" + log + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script, func() int {
		data, err := os.ReadFile(log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Count(string(data), "\n")
	}
}

func TestReviewCheckoutValidationAsksOnce(t *testing.T) {
	repo := setupRepo(t)
	path, calls := loggingGit(t)
	client := gitpkg.New(path)
	if err := client.ValidateReviewCheckout(context.Background(), filepath.Join(repo, ".git"), repo); err != nil {
		t.Fatal(err)
	}
	if n := calls(); n != 1 {
		t.Fatalf("validation took %d Git calls, want 1", n)
	}
	bare := filepath.Join(t.TempDir(), "bare.git")
	runGit(t, repo, "init", "--bare", bare)
	err := client.ValidateReviewCheckout(context.Background(), bare, bare)
	if err == nil || !strings.Contains(err.Error(), "must be run in a work tree") {
		t.Fatalf("bare: %v", err)
	}
}
