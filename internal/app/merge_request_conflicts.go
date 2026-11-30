package app

import (
	"context"
	"errors"
	"fmt"

	gitpkg "github.com/regb/workitem/internal/git"
)

// MergeRequestConflict reports a transition into conflict, not every observation
// of the same conflict. Callers can notify the requester without repeated notices.
type MergeRequestConflict struct {
	RequestID    string
	ItemID       string
	RevisionID   string
	TargetBranch string
	Files        []string
	Commits      []string
}

type mergeRequestTrialGit interface {
	TrialMergeMode(context.Context, string, string, string, string, bool) error
	ResolveBranchSHA(context.Context, string, string) (string, error)
}

// RefreshMergeRequestConflict tries only an outstanding request. It never
// publishes a ref or changes a checkout. A clean trial clears an older conflict.
func (a *App) RefreshMergeRequestConflict(ctx context.Context, opts ResolveOptions) (*MergeRequestConflict, error) {
	m, guard, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return nil, err
	}
	defer guard.Release()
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
	g, ok := a.Git.(mergeRequestTrialGit)
	if !ok {
		return nil, fmt.Errorf("configured Git adapter does not support merge request trials")
	}
	target, err := g.ResolveBranchSHA(ctx, m.Repository.OperationalRoot(), request.Target.Branch)
	if err != nil {
		return nil, err
	}
	err = g.TrialMergeMode(ctx, m.Repository.OperationalRoot(), revision.Base, revision.Commit, target, request.Rebase)
	var conflict *gitpkg.MergeConflictError
	conflicting := errors.As(err, &conflict)
	if err != nil && !conflicting {
		return nil, err
	}
	if request.Conflicting == conflicting {
		return nil, nil
	}
	for i := range state.Approvals {
		if state.Approvals[i].ID == request.ID {
			state.Approvals[i].Conflicting = conflicting
		}
	}
	if err := a.ReviewRecords.StoreReview(ctx, state, state.Version, fmt.Sprintf("merge-conflict-%s-%d", request.ID, state.Version), "merge_request_conflict", map[string]string{"revision_id": revision.ID, "target": request.Target.Branch, "conflicting": fmt.Sprint(conflicting)}); err != nil {
		return nil, err
	}
	if !conflicting {
		return nil, nil
	}
	return &MergeRequestConflict{RequestID: request.ID, ItemID: m.ID, RevisionID: revision.ID, TargetBranch: request.Target.Branch, Files: conflict.Files, Commits: conflict.Commits}, nil
}
