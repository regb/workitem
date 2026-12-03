package daemonapi_test

import (
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

func TestVerdictsAndRounds(t *testing.T) {
	t.Parallel()
	f, item, checkout := workspacesCheckout(t)
	own, _ := f.AgentClients(t, item)
	repo := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item}).Item.Repository.Id
	reviewer, _ := activeItem(t, f, repo, "reviewer")
	other, _ := f.AgentClients(t, reviewer.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(reviewer.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: item}, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	workspacesWrite(t, checkout, "example.txt", "one\n")
	reviewsCapture(t, f, item, checkout.Claim, "one")
	draft := call(t, own.Reviews.SaveReviewDraft, &v1.SaveReviewDraftRequest{ItemId: item, OperationId: "draft", Draft: &v1.ReviewDraft{Anchor: &v1.ReviewAnchor{RevisionId: "r1"}, Body: "Detail"}}).Result.DraftId
	publish := &v1.PublishReviewRoundRequest{ItemId: item, OperationId: "publish", RevisionId: "r1", DraftIds: []string{draft}}
	refused(t, connect.CodeInvalidArgument, other.Reviews.PublishReviewRound, publish)
	refused(t, connect.CodeInvalidArgument, f.Clients.Reviews.PublishReviewRound, publish)
	before := call(t, f.Clients.Reviews.GetReviewDrafts, &v1.GetReviewDraftsRequest{ItemId: item})
	if len(before.Drafts) != 1 {
		t.Fatal("missing verdict consumed draft", before)
	}
	for _, kind := range []v1.ApprovalKind{v1.ApprovalKind_APPROVAL_KIND_APPROVE, v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_APPROVAL, v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES} {
		refused(t, connect.CodePermissionDenied, own.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item, OperationId: "self-verdict", RevisionId: "r1", Kind: kind})
	}
	// Finish author permission checks before external verdict notices may
	// replace the fixture's synthetic author runtime and its credential.
	ownDraft := call(t, own.Reviews.SaveReviewDraft, &v1.SaveReviewDraftRequest{ItemId: item, OperationId: "own-draft", Draft: &v1.ReviewDraft{Anchor: &v1.ReviewAnchor{RevisionId: "r1"}, Body: "Author context"}}).Result.DraftId
	refused(t, connect.CodePermissionDenied, own.Reviews.PublishReviewRound, &v1.PublishReviewRoundRequest{ItemId: item, OperationId: "comment-only", RevisionId: "r1", DraftIds: []string{ownDraft}})
	call(t, f.Clients.Reviews.DeleteReviewDrafts, &v1.DeleteReviewDraftsRequest{ItemId: item, OperationId: "discard-own", DraftIds: []string{ownDraft}})
	publish.Verdict = &v1.ReviewVerdict{Kind: v1.ApprovalKind_APPROVAL_KIND_APPROVE, Message: "Summary"}
	refused(t, connect.CodePermissionDenied, own.Reviews.PublishReviewRound, publish)
	for _, kind := range []v1.ApprovalKind{v1.ApprovalKind_APPROVAL_KIND_APPROVE, v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_APPROVAL, v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES} {
		call(t, other.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item, OperationId: kind.String(), RevisionId: "r1", Kind: kind})
	}
	publish.Verdict.Kind = v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW
	if _, err := other.Reviews.PublishReviewRound(t.Context(), connect.NewRequest(publish)); err == nil {
		t.Fatal("merge request accepted as verdict")
	}
	if after := call(t, f.Clients.Reviews.GetReviewDrafts, &v1.GetReviewDraftsRequest{ItemId: item}); len(after.Drafts) != 1 {
		t.Fatal("invalid verdict consumed draft")
	}
	publish.Verdict.Kind = v1.ApprovalKind_APPROVAL_KIND_APPROVE
	round := call(t, other.Reviews.PublishReviewRound, publish)
	intent := call(t, f.Clients.Reviews.GetReviewIntent, &v1.GetReviewIntentRequest{ItemId: item, RevisionId: "r1"})
	verdict := intent.Approvals[len(intent.Approvals)-1]
	if round.Result.RoundId != "q1" || round.Result.ApprovalId != verdict.Id || verdict.RevisionId != "r1" || verdict.Message != "Summary" || verdict.Actor != model.ItemPrincipal(reviewer.Id) || !intent.Approved {
		t.Fatalf("round verdict not recorded: %v %v", round, intent)
	}
	if again := call(t, other.Reviews.PublishReviewRound, publish); !again.Result.Reused {
		t.Fatal("retry republished")
	}
}

// A merge that requires approval merges only an approved revision, and
// moves nothing otherwise: the latest verdict of each reviewer counts, a
// request for changes blocks, and --by names whose approval is needed.
func TestMergeRequiringApproval(t *testing.T) {
	t.Parallel()
	f, item, checkout := workspacesCheckout(t)
	repo := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item}).Item.Repository.Id
	reviewer, _ := activeItem(t, f, repo, "reviewer")
	other, _ := f.AgentClients(t, reviewer.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(reviewer.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: item}, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	workspacesWrite(t, checkout, "example.txt", "one\n")
	reviewsCapture(t, f, item, checkout.Claim, "one")
	main := git(t, checkout.Claim.Path, "rev-parse", "main")

	// Without a known revision there is nothing approval could cover.
	refused(t, connect.CodeFailedPrecondition, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: item, Local: true, RequireApproval: true})
	refused(t, connect.CodeInvalidArgument, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: item, Local: true, RevisionId: "r1", ApprovedBy: []string{"reviewer"}})
	fails := func(by []string, lacks string) {
		t.Helper()
		job := reposFinished(t, f, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: item, Local: true, RevisionId: "r1", RequireApproval: true, ApprovedBy: by}).Job)
		if job.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(job.Error, lacks) {
			t.Fatalf("want a refusal lacking %q, got %v", lacks, job)
		}
		if git(t, checkout.Claim.Path, "rev-parse", "main") != main {
			t.Fatal("a refused merge moved main")
		}
	}
	verdict := func(kind v1.ApprovalKind) {
		t.Helper()
		call(t, other.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item, OperationId: kind.String(), RevisionId: "r1", Kind: kind})
	}
	fails(nil, "an approval")
	verdict(v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES)
	fails(nil, "changes requested by "+model.ItemPrincipal(reviewer.Id))
	verdict(v1.ApprovalKind_APPROVAL_KIND_APPROVE)
	fails([]string{model.OperatorUser}, "an approval by "+model.OperatorUser)
	job := reposFinished(t, f, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: item, Local: true, RevisionId: "r1", ApprovedBy: []string{model.ItemPrincipal(reviewer.Id)}}).Job)
	if job.State != v1.JobState_JOB_STATE_SUCCEEDED || job.GetIntegration().GetRevisionId() != "r1" || git(t, checkout.Claim.Path, "rev-parse", "main") == main {
		t.Fatalf("an approved merge: %v", job)
	}
}
