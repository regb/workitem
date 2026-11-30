package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
)

// ItemUpstreamBranch resolves merge intent without changing it. Closed items
// remain useful for status and history, but cannot receive a default merge.
func (a *App) ItemUpstreamBranch(ctx context.Context, m model.Manifest, merging bool) (string, error) {
	var upstream model.Manifest
	var lookupErr error
	branch, err := model.UpstreamBranch(m, func(id string) (model.Manifest, bool) {
		item, err := a.Store.LoadManifest(id)
		if err != nil && !errors.Is(err, apperr.NotFound) {
			lookupErr = err
		}
		if m.Upstream != nil && id == m.Upstream.ItemID {
			upstream = item
		}
		return item, err == nil
	})
	if lookupErr != nil {
		return "", lookupErr
	}
	if err != nil {
		return "", err
	}
	if merging && upstream.State == model.StateClosed {
		return "", fmt.Errorf("upstream item is closed; set another upstream with wi edit --upstream")
	}
	if m.Upstream != nil && m.Upstream.Branch != "" {
		exists, err := a.Git.BranchExists(ctx, m.Repository.OperationalRoot(), branch)
		if err != nil {
			return "", err
		}
		if !exists {
			return "", apperr.Invalidf("upstream branch %q does not exist in the repository store", branch)
		}
	}
	if branch == "" && m.Repository.ID == "" && m.Upstream.Empty() {
		// Legacy unregistered items discover their local default as before.
		return a.Git.DefaultBranch(ctx, m.Repository.OperationalRoot())
	}
	if branch == "" {
		return "", fmt.Errorf("repository has no integration branch")
	}
	return branch, nil
}
