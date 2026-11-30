package app

import (
	"context"

	reviewcore "github.com/regb/workitem/internal/app/core/review"
)

// MergeRequest describes consent and the latest captured content observation.
// Outdated compares trees, not revision IDs.
type MergeRequest struct {
	reviewcore.Approval
	Outdated bool
}

// OutstandingMergeRequest is a record-only lookup for show, list and observers.
func (a *App) OutstandingMergeRequest(ctx context.Context, opts ResolveOptions) (*MergeRequest, error) {
	return a.outstandingMergeRequest(ctx, opts, false)
}

// CurrentMergeRequest checks the checkout at the point of a merge attempt.
func (a *App) CurrentMergeRequest(ctx context.Context, opts ResolveOptions) (*MergeRequest, error) {
	return a.outstandingMergeRequest(ctx, opts, true)
}

func (a *App) outstandingMergeRequest(ctx context.Context, opts ResolveOptions, exact bool) (*MergeRequest, error) {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil {
		return nil, err
	}
	state, err := a.ReviewRecords.LoadReview(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	request := state.OutstandingRequest()
	if request == nil {
		return nil, nil
	}
	revision, err := state.Find(request.Revision)
	if err != nil {
		return nil, err
	}
	tree := revision.Tree
	if len(state.Revisions) > 0 {
		tree = state.Revisions[len(state.Revisions)-1].Tree
	}
	if exact && m.Checkout.Claim != nil {
		slot, err := a.workspaceSlots().Slot(ctx, m)
		if err != nil {
			return nil, err
		}
		copies, _, err := a.attachedCopies(ctx, m)
		if err != nil {
			return nil, err
		}
		var excluded []string
		for _, copy := range copies {
			excluded = append(excluded, copy.File)
		}
		snapshot, err := slot.CaptureReviewSnapshot(ctx, excluded...)
		if err != nil {
			return nil, err
		}
		tree = snapshot.Tree
	}
	return &MergeRequest{Approval: *request, Outdated: tree != revision.Tree}, nil
}
