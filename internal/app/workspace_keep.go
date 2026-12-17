package app

import (
	"context"
	"fmt"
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

// slotEnvironment names the item's named environment for its slot's pool:
// "name@revision", so that a slot that ran with an environment serves only
// items holding the same revision of it. Empty without one.
func (a *App) slotEnvironment(ctx context.Context, m model.Manifest) (string, error) {
	if m.Environment == "" {
		return "", nil
	}
	if a.NamedEnvironment == nil {
		return "", fmt.Errorf("item %s holds environment %s, and this runtime cannot read environments", m.ID, m.Environment)
	}
	environment, err := a.NamedEnvironment(ctx, m.Repository.ID, m.Environment)
	if err != nil {
		return "", fmt.Errorf("read environment %s: %w", m.Environment, err)
	}
	return fmt.Sprintf("%s@%d", environment.Name, environment.Revision), nil
}
