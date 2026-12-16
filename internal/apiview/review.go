package apiview

import (
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	reviewcore "github.com/regb/workitem/internal/app/core/review"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func MergeRequestTarget(t reviewcore.Target) *v1.MergeRequestTarget {
	if t.Branch == "" {
		return nil
	}
	return &v1.MergeRequestTarget{Branch: t.Branch, ItemId: t.ItemID, RepositoryId: t.RepositoryID}
}

// MergeRequest projects an outstanding request and its live content observation.
func MergeRequest(a reviewcore.Approval, outdated bool) *v1.MergeRequest {
	return &v1.MergeRequest{Id: a.ID, RevisionId: a.Revision, Target: MergeRequestTarget(a.Target), Message: a.Message, Rebase: a.Rebase, RequestedAt: timestamppb.New(a.CreatedAt), Outdated: outdated, Conflicting: a.Conflicting, Actor: a.Actor}
}

func ReviewApproval(a reviewcore.Approval) *v1.ReviewApproval {
	kind := v1.ApprovalKind(v1.ApprovalKind_value["APPROVAL_KIND_"+strings.ToUpper(a.Kind)])
	return &v1.ReviewApproval{Id: a.ID, RevisionId: a.Revision, Kind: kind, Message: a.Message, CreatedAt: timestamppb.New(a.CreatedAt), Actor: a.Actor, Target: MergeRequestTarget(a.Target), Rebase: a.Rebase, Conflicting: a.Conflicting, CarriedFromRevisionId: a.CarriedFrom}
}

func ReviewMerge(m reviewcore.Merge) *v1.ReviewMerge {
	return &v1.ReviewMerge{RevisionId: m.Revision, Commit: m.Commit, Tree: m.Tree, TargetRef: m.Target, Before: m.Before, After: m.After, CreatedAt: timestamppb.New(m.CreatedAt), Actor: m.Actor, NotWhatWasReviewed: m.NotWhatWasReviewed, RequestId: m.RequestID}
}

// ReviewStanding presents where review of an item stands.
func ReviewStanding(s reviewcore.Standing) *v1.ReviewStanding {
	out := &v1.ReviewStanding{RevisionId: s.Revision, Current: s.Current}
	for _, v := range s.Verdicts {
		switch v.Kind {
		case "approve":
			out.ApprovedBy = append(out.ApprovedBy, v.Actor)
		case "request_changes":
			out.ChangesRequestedBy = append(out.ChangesRequestedBy, v.Actor)
		}
		if v.CarriedFrom != "" {
			out.CarriedFrom = v.CarriedFrom
		}
	}
	return out
}
