package apiview

import (
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	reviewcore "github.com/regb/workitem/internal/app/core/review"
)

func TestMergeRequestProjection(t *testing.T) {
	at := time.Now().UTC()
	approval := reviewcore.Approval{ID: "a1", Kind: "request_review", Revision: "r2", Actor: "item:requester", Target: reviewcore.Target{Branch: "topic", ItemID: "target", RepositoryID: "repo"}, Message: "proposed", Rebase: true, Conflicting: true, CreatedAt: at}
	request := MergeRequest(approval, true)
	if request.RevisionId != "r2" || request.Target.Branch != "topic" || request.Target.ItemId != "target" || request.Target.RepositoryId != "repo" || !request.Outdated || !request.Conflicting || !request.Rebase || !request.RequestedAt.AsTime().Equal(at) || request.Actor != approval.Actor {
		t.Fatal(request)
	}
	projected := ReviewApproval(approval)
	if projected.Kind != v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW || projected.Actor != approval.Actor || !projected.Conflicting || !projected.Rebase {
		t.Fatal(projected)
	}
	approval.Kind = "withdraw_request"
	if ReviewApproval(approval).Kind != v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_REQUEST {
		t.Fatal("withdrawal kind lost")
	}
	merge := ReviewMerge(reviewcore.Merge{Revision: "r2", Actor: "owner", NotWhatWasReviewed: true, RequestID: "a1", CreatedAt: at})
	if merge.Actor != "owner" || !merge.NotWhatWasReviewed || merge.RequestId != "a1" {
		t.Fatal(merge)
	}
}
