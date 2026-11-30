package app

import (
	"context"
	"fmt"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
)

// ItemUpstreamBranch resolves merge intent without changing it. Closed items
// remain useful for status and history, but cannot receive a default merge.
func (a *App) ItemUpstreamBranch(ctx context.Context, m model.Manifest, merging bool) (string, error) {
	var items []model.Manifest
	if m.Upstream != nil && m.Upstream.ItemID != "" {
		var errs []error
		items, errs = a.Store.ListManifests()
		if len(errs) > 0 {
			return "", errs[0]
		}
	}
	branch, err := model.UpstreamBranch(m, items)
	if err != nil {
		return "", err
	}
	if merging && m.Upstream != nil && m.Upstream.ItemID != "" {
		for _, item := range items {
			if item.ID == m.Upstream.ItemID && item.State == model.StateClosed {
				return "", fmt.Errorf("upstream item is closed; set another upstream with wi edit --upstream")
			}
		}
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
