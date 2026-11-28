package daemonapi

import (
	"context"
	"errors"
	"strings"
	"time"

	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/workspacefiles"
)

func pathDepth(file string) int { return strings.Count(strings.TrimSuffix(file, "/"), "/") }
func findFiles(ctx context.Context, dir, query string) ([]string, error) {
	return workspacefiles.Search(ctx, gitpkg.New("git").ListFiles, dir, query)
}

// findCommitFiles fuzzy-finds paths in a commit of a bare repository, for
// work that has no worktree yet: new work, starting from the integration
// branch.
func findCommitFiles(ctx context.Context, gitDir, commit, query string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	listed, err := gitpkg.New("git").ListCommitFiles(ctx, gitDir, commit)
	if err != nil {
		return nil, errors.New("could not list the project's files")
	}
	return workspacefiles.RankMentionPaths(ctx, listed, query)
}
