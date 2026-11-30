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
	branch, upstream, err := a.itemUpstream(m)
	if err != nil {
		return "", err
	}
	if merging && upstream.State == model.StateClosed {
		return "", fmt.Errorf("upstream item is closed; set another upstream with wi edit --upstream")
	}
	if m.Upstream != nil && (m.Upstream.Branch != "" || merging && m.Upstream.ItemID != "") {
		exists, err := a.Git.BranchExists(ctx, m.Repository.OperationalRoot(), branch)
		if err != nil {
			return "", err
		}
		if !exists {
			if upstream.ID != "" {
				return "", fmt.Errorf("upstream item %s has no branch yet; start the upstream item first with wi start %s", upstream.ID, upstream.ID)
			}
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

// ItemUpstreamBase resolves the ref used for creation and review comparisons.
// Before an upstream item's branch is materialized, use its immutable starting
// commit, where that branch will start. Merge targets still require a branch.
func (a *App) ItemUpstreamBase(ctx context.Context, m model.Manifest) (string, error) {
	branch, upstream, err := a.itemUpstream(m)
	if err != nil {
		return "", err
	}
	if upstream.ID != "" {
		exists, err := a.Git.BranchExists(ctx, m.Repository.OperationalRoot(), branch)
		if err != nil {
			return "", err
		}
		if !exists {
			if upstream.Repository.CreatedFromCommit == "" {
				return "", fmt.Errorf("upstream item %s has no starting commit", upstream.ID)
			}
			return upstream.Repository.CreatedFromCommit, nil
		}
	} else {
		branch, err = a.ItemUpstreamBranch(ctx, m, false)
		if err != nil {
			return "", err
		}
	}
	return "refs/heads/" + branch, nil
}

func (a *App) itemUpstream(m model.Manifest) (string, model.Manifest, error) {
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
		return "", model.Manifest{}, lookupErr
	}
	return branch, upstream, err
}
