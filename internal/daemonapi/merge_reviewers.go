package daemonapi

import (
	"context"
	"fmt"

	reviewcore "github.com/regb/workitem/internal/app/core/review"
	"github.com/regb/workitem/internal/model"
)

// mergeApprovalRequirement excludes the author's control tree. Below the
// merger, sharing an item owner is not independent review. The merger can
// explicitly choose a sibling reviewer, but never the author or its children.
func (s *Server) mergeApprovalRequirement(ctx context.Context, source model.Manifest, merger string, reviewers []string) (reviewcore.Requirement, error) {
	manifests, err := s.Local.ListManifests(ctx)
	if err != nil {
		return reviewcore.Requirement{}, err
	}
	byID := make(map[string]model.Manifest, len(manifests))
	for _, m := range manifests {
		byID[m.ID] = m
	}
	lookup := func(id string) (model.Manifest, bool) { m, ok := byID[id]; return m, ok }
	roots := map[string]bool{source.ID: true}
	if len(reviewers) == 0 {
		for _, owner := range model.OwnerChain(source, lookup) {
			if model.ItemPrincipal(owner.ID) == merger {
				break
			}
			roots[owner.ID] = true
		}
	}
	excluded := []string{}
	for _, m := range manifests {
		reject := roots[m.ID]
		for _, owner := range model.OwnerChain(m, lookup) {
			reject = reject || roots[owner.ID]
		}
		if reject {
			excluded = append(excluded, model.ItemPrincipal(m.ID))
		}
	}
	for _, reviewer := range reviewers {
		for _, actor := range excluded {
			if reviewer == actor {
				return reviewcore.Requirement{}, precondition(fmt.Sprintf("approved_by cannot name %s: the source item's own agent and its delegations cannot approve its work", reviewer))
			}
		}
	}
	return reviewcore.Requirement{Reviewers: reviewers, ExcludedReviewers: excluded}, nil
}
