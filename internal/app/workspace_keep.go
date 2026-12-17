package app

import (
	"context"
	"strings"

	"github.com/regb/workitem/internal/config"
	"github.com/regb/workitem/internal/model"
)

// repositoryKeepPaths reads the paths a repository keeps when a warm slot is
// cleaned for one of its items: [workspace] keep in its .config/wi.toml on
// the integration branch, in the store, so that no branch or slot can
// change what survives. A repository without the file keeps nothing; an
// invalid list is refused.
func (a *App) repositoryKeepPaths(ctx context.Context, m model.Manifest) ([]string, error) {
	root := m.Repository.OperationalRoot()
	branch := defaultBranch(ctx, m.Repository)
	if root == "" || branch == "" {
		return nil, nil
	}
	content, err := a.storeGit().ReadBlob(ctx, root, "refs/heads/"+branch, config.ProjectConfigRelativePath)
	if err != nil {
		// No project configuration on the integration branch keeps nothing.
		return nil, nil
	}
	project, _, err := config.ReadProject(strings.NewReader(content))
	if err != nil {
		return nil, err
	}
	return project.Workspace.Keep, nil
}
