package app

import (
	"context"
	"errors"
	"strings"

	"github.com/regb/workitem/internal/model"
)

// MergeTarget is the final branch and, when it belongs to an item, that item's
// identity. Item branches remain item targets even without a claimed checkout.
type MergeTarget struct {
	Branch       string
	ItemID       string
	RepositoryID string
}

// ResolveMergeTarget resolves intent once, before authorization or merge input
// capture. Execution must use Branch rather than resolve the upstream again.
func (a *App) ResolveMergeTarget(ctx context.Context, source model.Manifest, explicit string) (MergeTarget, error) {
	branch := strings.TrimSpace(explicit)
	if branch == "" {
		var err error
		branch, err = a.ItemUpstreamBranch(ctx, source, true)
		if err != nil {
			return MergeTarget{}, err
		}
	}
	// Git accepts both spellings; authorization must not treat refs/heads/X as
	// a bare branch when X belongs to an item.
	branch = strings.TrimPrefix(branch, "refs/heads/")
	target := MergeTarget{Branch: branch, RepositoryID: source.Repository.ID}
	items, errs := a.Store.ListManifests()
	if len(errs) != 0 {
		return MergeTarget{}, errors.Join(errs...)
	}
	for _, item := range items {
		if model.RepositoryKey(item.Repository) == model.RepositoryKey(source.Repository) && item.Checkout.Specification.Branch == branch {
			target.ItemID = item.ID
			break
		}
	}
	return target, nil
}
