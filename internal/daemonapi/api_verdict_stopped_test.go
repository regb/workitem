package daemonapi_test

import (
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/daemonapi"
	"github.com/regb/workitem/internal/model"
)

func TestVerdictPublicationWakesStoppedAuthorButNotForItsOwnCause(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	owner, _ := activeItem(t, f, repo, "Owner")
	item, checkout := activeItem(t, f, repo, "Author")
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: item.Id, Owner: model.ItemPrincipal(owner.Id)})
	revision := reviewsCapture(t, f, item.Id, checkout.Claim, "snapshot").Revision.Id
	startAgent(t, f, owner.Id)
	// Even changes requested by the author's own agent must not wake it.
	ctx := model.WithOrigin(daemonapi.AsItemAgent(t.Context(), item.Id), model.Origin{Actor: model.ItemPrincipal(item.Id)})
	_, err := f.API().SetReviewIntent(ctx, connect.NewRequest(&v1.SetReviewIntentRequest{ItemId: item.Id, RevisionId: revision, OperationId: "self", Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES, Message: "self summary"}))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "owner heard self verdict", func() bool {
		return strings.Contains(strings.Join(verdictNotices(t, f, owner.Id), "\n"), "self summary")
	})
	apitest.WaitIdle(t, f.Clients, owner.Id)
	if call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).GetAgent().GetOnline() {
		t.Fatal("own cause woke author")
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: owner.Id, Force: true, ConfirmAttachedTerminal: true})
	draft := call(t, f.Clients.Reviews.SaveReviewDraft, &v1.SaveReviewDraftRequest{ItemId: item.Id, OperationId: "draft", Draft: &v1.ReviewDraft{Anchor: &v1.ReviewAnchor{RevisionId: revision}, Body: "Read this in threads"}}).Result.DraftId
	req := &v1.PublishReviewRoundRequest{ItemId: item.Id, RevisionId: revision, OperationId: "publish", DraftIds: []string{draft}, Verdict: &v1.ReviewVerdict{Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES, Message: "published changes"}}
	call(t, f.Clients.Reviews.PublishReviewRound, req)
	eventually(t, "published verdict woke author", func() bool {
		return strings.Contains(strings.Join(verdictNotices(t, f, item.Id), "\n"), "published changes")
	})
	apitest.WaitIdle(t, f.Clients, item.Id)
	if call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: owner.Id}).GetAgent().GetOnline() {
		t.Fatal("published changes woke owner")
	}
	if !call(t, f.Clients.Reviews.PublishReviewRound, req).Result.Reused {
		t.Fatal("publication retry was not reused")
	}
}
