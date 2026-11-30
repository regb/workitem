package app

import (
	"context"

	reviewcore "github.com/regb/workitem/internal/app/core/review"
	gitpkg "github.com/regb/workitem/internal/git"
)

// MergeRequest is the outstanding request plus a live checkout observation.
// Outdated compares content, not the latest automatically captured revision ID.
type MergeRequest struct {
	reviewcore.Approval
	Outdated bool
}

func (a *App) OutstandingMergeRequest(ctx context.Context, opts ResolveOptions) (*MergeRequest, error) {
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
	out := &MergeRequest{Approval: *request}
	var tree string
	if m.Checkout.Claim != nil {
		slot, err := a.workspaceSlots().Slot(ctx, m)
		if err != nil {
			return nil, err
		}
		snapshot, err := slot.CaptureReviewSnapshot(ctx)
		if err != nil {
			return nil, err
		}
		tree = snapshot.Tree
	} else {
		tree, err = gitpkg.New("git").ReviewResolve(ctx, m.Repository.OperationalRoot(), "refs/heads/"+m.Checkout.Specification.Branch+"^{tree}")
		if err != nil {
			return nil, err
		}
	}
	out.Outdated = tree != revision.Tree
	return out, nil
}
