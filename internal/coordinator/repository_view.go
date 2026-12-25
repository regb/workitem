package coordinator

import (
	"context"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
	"path/filepath"
)

// RepositoryView combines registry identity with an optional live Git
// observation. It is never persisted as the repository record.
type RepositoryView struct {
	model.OwnedRepository
	Upstream       *model.RepositoryUpstream `json:"upstream,omitempty"`
	UpstreamSource string                    `json:"upstream_source,omitempty"`
	UpstreamError  string                    `json:"upstream_error,omitempty"`
}

func (d *Database) repositoryView(ctx context.Context, repo model.OwnedRepository) (RepositoryView, error) {
	path, err := model.OwnedRepositoryGitDir(filepath.Dir(d.path), repo.ID)
	if err != nil {
		return RepositoryView{}, err
	}
	up, err := gitpkg.New("git").BranchUpstream(ctx, path, repo.IntegrationBranch)
	view := RepositoryView{OwnedRepository: repo, Upstream: up, UpstreamSource: "git"}
	if err != nil {
		view.UpstreamError = err.Error()
	}
	return view, nil
}

// listRepositoriesQuery is what a list of repositories includes. Observing
// upstreams runs Git in each repository listed.
type listRepositoriesQuery struct {
	ObserveUpstream bool `json:"observe_upstream"`
	SkipArchived    bool `json:"skip_archived,omitempty"`
}

// ListRepositoryViews lists the repositories with the upstream each one's
// Git configuration names.
func (c *Client) ListRepositoryViews(ctx context.Context, archived bool) ([]RepositoryView, error) {
	var result []RepositoryView
	err := c.Call(ctx, MethodListRepositories, listRepositoriesQuery{ObserveUpstream: true, SkipArchived: !archived}, &result)
	return result, err
}

func (c *Client) RepositoryViewSource(ctx context.Context, selector, revision string) (RepositorySourceResult, error) {
	var result RepositorySourceResult
	err := c.Call(ctx, MethodRepositorySource, RepositorySourceRequest{Selector: selector, Revision: revision, ObserveUpstream: true}, &result)
	return result, err
}
