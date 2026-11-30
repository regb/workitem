package git_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	gitpkg "github.com/regb/workitem/internal/git"
)

func TestMergeConflictCapsTargetCommits(t *testing.T) {
	dir := setupRepo(t)
	g := gitpkg.New("git")
	base := runGitOutput(t, dir, "rev-parse", "HEAD")
	runGit(t, dir, "switch", "-c", "topic")
	head := mergeFixtureCommit(t, dir, "README.md", "topic\n", "topic")
	runGit(t, dir, "switch", "-c", "target", base)
	target := mergeFixtureCommit(t, dir, "README.md", "target\n", "oldest conflict")
	for i := 1; i <= 12; i++ {
		runGit(t, dir, "commit", "--allow-empty", "-m", fmt.Sprintf("target-%02d", i))
	}
	target = runGitOutput(t, dir, "rev-parse", "HEAD")
	ctx := context.Background()
	for _, mode := range []string{"trial", "squash", "keep"} {
		t.Run(mode, func(t *testing.T) {
			var err error
			if mode == "trial" {
				err = g.TrialMerge(ctx, dir, base, head, target)
			} else {
				_, err = g.StoreMerge(ctx, dir, base, head, head, target, mode == "keep", "merge")
			}
			var conflict *gitpkg.MergeConflictError
			if !errors.As(err, &conflict) {
				t.Fatalf("expected conflict: %v", err)
			}
			if len(conflict.Commits) != 11 || !strings.Contains(conflict.Commits[0], "target-12") || conflict.Commits[10] != "... 3 more target commits" {
				t.Fatalf("commits: %v", conflict.Commits)
			}
			if strings.Contains(err.Error(), "oldest conflict") || !strings.Contains(err.Error(), "3 more target commits") {
				t.Fatal(err)
			}
		})
	}
}
