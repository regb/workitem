package daemonapi_test

import (
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

func TestMergeSiblingReviewDependsOnMergerAndExplicitChoice(t *testing.T) {
	for _, mode := range []string{"person-explicit", "owner-implicit", "person-verdict"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, source, checkout := workspacesCheckout(t)
			repo := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: source}).Item.Repository.Id
			parent, parentCheckout := activeItem(t, f, repo, "parent")
			sibling, _ := activeItem(t, f, repo, "sibling")
			for _, id := range []string{source, sibling.Id} {
				call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: id, Owner: model.ItemPrincipal(parent.Id)})
			}
			reviewer, _ := f.AgentClients(t, sibling.Id)
			call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(sibling.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: source}, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
			workspacesWrite(t, checkout, "example.txt", "one\n")
			reviewsCapture(t, f, source, checkout.Claim, "one")
			if mode == "person-verdict" {
				reviewer = f.Clients
			}
			call(t, reviewer.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: source, RevisionId: "r1", OperationId: "approve", Kind: v1.ApprovalKind_APPROVAL_KIND_APPROVE})
			merger := f.Clients
			request := &v1.IntegrateItemRequest{ItemId: source, RevisionId: "r1", Local: true, RequireApproval: true}
			if mode == "person-explicit" {
				request.ApprovedBy = []string{model.ItemPrincipal(sibling.Id)}
			}
			if mode == "owner-implicit" {
				merger, _ = f.AgentClients(t, parent.Id)
				request.TargetBranch = parentCheckout.Branch
			}
			job := reposFinished(t, f, call(t, merger.Repositories.IntegrateItem, request).Job)
			if job.State != v1.JobState_JOB_STATE_SUCCEEDED {
				t.Fatalf("valid review refused: %v", job)
			}
		})
	}
}
