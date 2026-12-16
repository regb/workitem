package git_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitpkg "github.com/regb/workitem/internal/git"
)

func mergeFixtureCommit(t *testing.T, dir, path, content, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", message)
	return runGitOutput(t, dir, "rev-parse", "HEAD")
}
func TestStoreMergeReplayDropsEmptyAndPreservesMetadata(t *testing.T) {
	ctx := context.Background()
	g := gitpkg.New("git")
	dir := setupRepo(t)
	base := runGitOutput(t, dir, "rev-parse", "HEAD")
	runGit(t, dir, "switch", "-c", "topic")
	mergeFixtureCommit(t, dir, "first", "same\n", "already present")
	runGit(t, dir, "commit", "--allow-empty", "-m", "initially empty")
	head := mergeFixtureCommit(t, dir, "second", "new\n", "keep this message")
	runGit(t, dir, "switch", "-c", "target", base)
	target := mergeFixtureCommit(t, dir, "first", "same\n", "upstream equivalent")
	runGit(t, dir, "switch", "topic")
	// Checkpoint-like input, which must never become an ordinary ancestor.
	tree, _ := g.ReviewTree(ctx, dir, head)
	input, err := g.SquashCommit(ctx, dir, tree, head, "private snapshot")
	if err != nil {
		t.Fatal(err)
	}
	before := runGitOutput(t, dir, "show-ref")
	result, err := g.StoreMerge(ctx, dir, base, input, head, target, true, "unused")
	if err != nil {
		t.Fatal(err)
	}
	if runGitOutput(t, dir, "rev-list", "--count", target+".."+result.Commit) != "2" {
		t.Fatal("initially empty commit lost or newly empty commit retained")
	}
	if runGitOutput(t, dir, "show", "-s", "--format=%an <%ae>%n%B", result.Commit) != runGitOutput(t, dir, "show", "-s", "--format=%an <%ae>%n%B", head) {
		t.Fatal("metadata changed")
	}
	if runGitOutput(t, dir, "show-ref") != before {
		t.Fatal("trial published refs")
	}
	if ancestor, err := g.IsAncestor(ctx, dir, input, result.Commit); err != nil || ancestor {
		t.Fatal("private snapshot published as ancestor", err)
	}
}
func TestStoreMergeUsesTargetAttributesAndIgnoresExternalDrivers(t *testing.T) {
	for _, driver := range []string{"union", "evil"} {
		t.Run(driver, func(t *testing.T) {
			dir := setupRepo(t)
			g := gitpkg.New("git")
			ctx := context.Background()
			base := runGitOutput(t, dir, "rev-parse", "HEAD")
			runGit(t, dir, "switch", "-c", "topic")
			head := mergeFixtureCommit(t, dir, "README.md", "topic\n", "topic change")
			runGit(t, dir, "switch", "-c", "target", base)
			mergeFixtureCommit(t, dir, ".gitattributes", "README.md merge="+driver+"\n", "target attributes")
			target := mergeFixtureCommit(t, dir, "README.md", "target\n", "target change")
			marker := filepath.Join(t.TempDir(), "executed")
			runGit(t, dir, "config", "merge.evil.driver", "touch "+marker)
			tree, _ := g.ReviewTree(ctx, dir, head)
			input, err := g.SquashCommit(ctx, dir, tree, head, "snapshot")
			if err != nil {
				t.Fatal(err)
			}
			// Store HEAD's attributes deliberately differ from the target's.
			runGit(t, dir, "switch", "topic")
			result, err := g.StoreMerge(ctx, dir, base, input, head, target, false, "integrated")
			if driver == "union" {
				if err != nil {
					t.Fatal(err)
				}
				contents := runGitOutput(t, dir, "show", result.Commit+":README.md")
				if !strings.Contains(contents, "topic") || !strings.Contains(contents, "target") {
					t.Fatal(contents)
				}
			} else {
				var conflict *gitpkg.MergeConflictError
				if !errors.As(err, &conflict) {
					t.Fatal("external driver should default to text conflict", err)
				}
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("external merge driver ran", err)
			}
		})
	}
}
func TestPublishMergeRefsFencesBothBranches(t *testing.T) {
	dir := setupRepo(t)
	g := gitpkg.New("git")
	ctx := context.Background()
	base := runGitOutput(t, dir, "rev-parse", "HEAD")
	runGit(t, dir, "branch", "source", base)
	runGit(t, dir, "branch", "target", base)
	result := mergeFixtureCommit(t, dir, "new", "result\n", "new result")
	for _, moved := range []string{"source", "target"} {
		t.Run(moved, func(t *testing.T) {
			runGit(t, dir, "update-ref", "refs/heads/source", base)
			runGit(t, dir, "update-ref", "refs/heads/target", base)
			runGit(t, dir, "update-ref", "refs/heads/"+moved, result)
			before := runGitOutput(t, dir, "show-ref")
			if err := g.PublishMergeRefs(ctx, dir, "refs/heads/source", base, "refs/heads/target", base, result); err == nil {
				t.Fatal("stale transaction succeeded")
			}
			if runGitOutput(t, dir, "show-ref") != before {
				t.Fatal("failed transaction changed other ref")
			}
		})
	}
	runGit(t, dir, "update-ref", "refs/heads/source", base)
	runGit(t, dir, "update-ref", "refs/heads/target", base)
	if err := g.PublishMergeRefs(ctx, dir, "refs/heads/source", base, "refs/heads/target", base, result); err != nil {
		t.Fatal(err)
	}
	for _, branch := range []string{"source", "target"} {
		if runGitOutput(t, dir, "rev-parse", branch) != result {
			t.Fatal("ref not published")
		}
	}
}
func TestReviewPatchComparisonIgnoresBaseButDetectsDroppedEdit(t *testing.T) {
	dir := setupRepo(t)
	g := gitpkg.New("git")
	ctx := context.Background()
	base := mergeFixtureCommit(t, dir, "README.md", "one\ntwo\nthree\nfour\nfive\n", "base")
	runGit(t, dir, "switch", "-c", "topic")
	head := mergeFixtureCommit(t, dir, "README.md", "ONE\ntwo\nthree\nfour\nfive\n", "reviewed edit")
	runGit(t, dir, "switch", "-c", "target", base)
	target := mergeFixtureCommit(t, dir, "README.md", "one\ntwo\nthree\nfour\nFIVE\n", "disjoint target edit")
	merged, err := g.StoreMerge(ctx, dir, base, head, head, target, false, "merge")
	if err != nil {
		t.Fatal(err)
	}
	same, err := g.ReviewPatchEqual(ctx, dir, base, head, target, merged.Commit)
	if err != nil || !same {
		t.Fatal("same edit on a new base reported different", err)
	}
	same, err = g.ReviewPatchEqual(ctx, dir, base, head, target, target)
	if err != nil || same {
		t.Fatal("dropped edit not detected", err)
	}
}

// A trivial rebase replays the reviewed change onto the new base to exactly
// the new tree: a further edit, or a conflict, is not one.
func TestTrivialRebaseRecognizesOnlyTheSameChange(t *testing.T) {
	ctx := context.Background()
	g := gitpkg.New("git")
	dir := setupRepo(t)
	base := runGitOutput(t, dir, "rev-parse", "HEAD")
	runGit(t, dir, "switch", "-c", "topic")
	reviewed := mergeFixtureCommit(t, dir, "feature", "feature\n", "feature")
	runGit(t, dir, "switch", "-c", "upstream", base)
	onto := mergeFixtureCommit(t, dir, "other", "other\n", "elsewhere")
	runGit(t, dir, "switch", "-c", "rebased", onto)
	rebased := mergeFixtureCommit(t, dir, "feature", "feature\n", "feature again")
	edited := mergeFixtureCommit(t, dir, "feature", "feature, edited\n", "edited")
	tree := func(commit string) string { t.Helper(); out, _ := g.ReviewTree(ctx, dir, commit); return out }
	for name, want := range map[string]bool{rebased: true, edited: false} {
		got, err := g.TrivialRebase(ctx, dir, base, reviewed, onto, tree(name))
		if err != nil || got != want {
			t.Fatalf("trivial rebase to %s: %v %v, want %v", name, got, err, want)
		}
	}
	runGit(t, dir, "switch", "-c", "clash", base)
	clash := mergeFixtureCommit(t, dir, "feature", "upstream feature\n", "clash")
	if got, err := g.TrivialRebase(ctx, dir, base, reviewed, clash, tree(clash)); err != nil || got {
		t.Fatalf("a conflicting replay: %v %v", got, err)
	}
}
