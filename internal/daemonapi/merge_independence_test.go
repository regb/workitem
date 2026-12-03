package daemonapi_test

import (
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

func TestMergeRejectsAuthorControlledReview(t *testing.T) {
	t.Parallel()
	f, source, checkout := workspacesCheckout(t)
	repo := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: source}).Item.Repository.Id
	orchestrator, _ := activeItem(t, f, repo, "orchestrator")
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: source, Owner: model.ItemPrincipal(orchestrator.Id)})
	child, _ := activeItem(t, f, repo, "arbitrary-label")
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: child.Id, Owner: model.ItemPrincipal(source)})
	grandchild, _ := activeItem(t, f, repo, "grandchild")
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: grandchild.Id, Owner: model.ItemPrincipal(child.Id)})
	sibling, _ := activeItem(t, f, repo, "sibling")
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: sibling.Id, Owner: model.ItemPrincipal(orchestrator.Id)})
	independent, _ := activeItem(t, f, repo, "independent")
	workspacesWrite(t, checkout, "example.txt", "one\n")
	reviewsCapture(t, f, source, checkout.Claim, "one")
	main := git(t, checkout.Claim.Path, "rev-parse", "main")
	verdict := func(id string, kind v1.ApprovalKind, op string) {
		t.Helper()
		agent, _ := f.AgentClients(t, id)
		call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: source}, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
		call(t, agent.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: source, RevisionId: "r1", OperationId: op, Kind: kind})
	}
	merge := func(by []string) *v1.Job {
		t.Helper()
		return reposFinished(t, f, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: source, RevisionId: "r1", Local: true, RequireApproval: true, ApprovedBy: by}).Job)
	}
	for _, id := range []string{child.Id, grandchild.Id, sibling.Id, orchestrator.Id} {
		verdict(id, v1.ApprovalKind_APPROVAL_KIND_APPROVE, "approve-"+id)
		if job := merge(nil); job.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(job.Error, "an approval") {
			t.Fatalf("controlled review counted: %v", job)
		}
	}
	for _, id := range []string{source, child.Id, grandchild.Id} {
		err := refused(t, connect.CodeFailedPrecondition, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: source, RevisionId: "r1", Local: true, ApprovedBy: []string{model.ItemPrincipal(id)}})
		_ = err
	}
	for _, id := range []string{child.Id, grandchild.Id, sibling.Id, orchestrator.Id} {
		verdict(id, v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES, "changes-"+id)
	}
	if git(t, checkout.Claim.Path, "rev-parse", "main") != main {
		t.Fatal("refused merge moved main")
	}
	verdict(independent.Id, v1.ApprovalKind_APPROVAL_KIND_APPROVE, "independent")
	if job := merge(nil); job.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatalf("independent review did not count or controlled changes blocked: %v", job)
	}
}
