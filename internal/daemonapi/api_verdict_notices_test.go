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

func verdictNotices(t *testing.T, f *apitest.Fixture, item string) []string {
	t.Helper()
	var out []string
	for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item}).Messages {
		if text := messageText(m); m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.HasPrefix(text, "wi notice") && strings.Contains(text, "recorded ") {
			out = append(out, text)
		}
	}
	return out
}

func TestVerdictNoticesWakeOnlyAuthorsForChanges(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	owner, _ := activeItem(t, f, repo, "Orchestrator")
	item, checkout := activeItem(t, f, repo, "Author")
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: item.Id, Owner: model.ItemPrincipal(owner.Id)})
	revision := reviewsCapture(t, f, item.Id, checkout.Claim, "snapshot").Revision.Id
	// Approve and withdraw do not start either stopped receiver.
	for _, kind := range []v1.ApprovalKind{v1.ApprovalKind_APPROVAL_KIND_APPROVE, v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_APPROVAL} {
		call(t, f.Clients.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item.Id, RevisionId: revision, OperationId: kind.String(), Kind: kind, Message: "stopped summary"})
	}
	// A changes request wakes the author, not its stopped owner.
	call(t, f.Clients.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item.Id, RevisionId: revision, OperationId: "wake", Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES, Message: "Wake to fix"})
	eventually(t, "author awakened", func() bool { return len(verdictNotices(t, f, item.Id)) > 0 })
	apitest.WaitIdle(t, f.Clients, item.Id)
	if call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: owner.Id}).GetAgent().GetOnline() {
		t.Fatal("request_changes started owner")
	}
	startAgent(t, f, owner.Id)
	req := &v1.SetReviewIntentRequest{ItemId: item.Id, RevisionId: revision, OperationId: "changes", Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES, Message: "Fix the timeout"}
	call(t, f.Clients.Reviews.SetReviewIntent, req)
	for _, receiver := range []string{item.Id, owner.Id} {
		eventually(t, "verdict to "+receiver, func() bool {
			return strings.Contains(strings.Join(verdictNotices(t, f, receiver), "\n"), "Fix the timeout")
		})
		apitest.WaitIdle(t, f.Clients, receiver)
		text := strings.Join(verdictNotices(t, f, receiver), "\n")
		for _, part := range []string{"request_changes", revision, "Fix the timeout", "wi review threads", "wi merge --item " + item.Id + " --request"} {
			if !strings.Contains(text, part) {
				t.Fatalf("notice lacks %q: %s", part, text)
			}
		}
	}
	if !call(t, f.Clients.Reviews.SetReviewIntent, req).Result.Reused {
		t.Fatal("retry not reused")
	}
	// An approval round uses the same wi notice path, without quoting threads.
	draft := call(t, f.Clients.Reviews.SaveReviewDraft, &v1.SaveReviewDraftRequest{ItemId: item.Id, OperationId: "draft", Draft: &v1.ReviewDraft{Anchor: &v1.ReviewAnchor{RevisionId: revision}, Body: "private thread body"}}).Result.DraftId
	call(t, f.Clients.Reviews.PublishReviewRound, &v1.PublishReviewRoundRequest{ItemId: item.Id, RevisionId: revision, OperationId: "round", DraftIds: []string{draft}, Verdict: &v1.ReviewVerdict{Kind: v1.ApprovalKind_APPROVAL_KIND_APPROVE, Message: "Ready now"}})
	for _, receiver := range []string{item.Id, owner.Id} {
		eventually(t, "approval summary", func() bool { return strings.Contains(strings.Join(verdictNotices(t, f, receiver), "\n"), "Ready now") })
		apitest.WaitIdle(t, f.Clients, receiver)
		notices := verdictNotices(t, f, receiver)
		if strings.Contains(strings.Join(notices, "\n"), "private thread body") {
			t.Fatal("quoted thread body")
		}
		// No duplicate changes notice from retry.
		count := strings.Count(strings.Join(notices, "\n"), "Fix the timeout")
		if count != 1 {
			t.Fatalf("changes summary appeared %d times: %v", count, notices)
		}
	}
}

func TestVerdictNoticesJoinWhileBusyAndSuppressOwnCause(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	owner, _ := activeItem(t, f, repo, "Owner")
	item, checkout := activeItem(t, f, repo, "Author")
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: item.Id, Owner: model.ItemPrincipal(owner.Id)})
	revision := reviewsCapture(t, f, item.Id, checkout.Claim, "snapshot").Revision.Id
	for _, receiver := range []string{item.Id, owner.Id} {
		startAgent(t, f, receiver)
		call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: receiver, Text: "hold busy agent", Delivery: v1.Delivery_DELIVERY_PROMPT})
		apitest.WaitHistory(t, f.Clients, receiver, 1)
	}
	// Direct handler calls retain real runtimes while identifying the item's
	// own agent as the reviewer, exactly as an authenticated API call does.
	for i, reviewer := range []string{item.Id, owner.Id} {
		ctx := model.WithOrigin(daemonapi.AsItemAgent(t.Context(), reviewer), model.Origin{Actor: model.ItemPrincipal(reviewer)})
		_, err := f.API().SetReviewIntent(ctx, connect.NewRequest(&v1.SetReviewIntentRequest{ItemId: item.Id, RevisionId: revision, OperationId: []string{"author-verdict", "owner-verdict"}[i], Kind: v1.ApprovalKind_APPROVAL_KIND_APPROVE, Message: "from " + reviewer}))
		if err != nil {
			t.Fatal(err)
		}
	}
	call(t, f.Clients.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item.Id, RevisionId: revision, OperationId: "person-verdict", Kind: v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_APPROVAL, Message: "person summary"})
	eventually(t, "joined held verdicts", func() bool {
		raw, err := f.Core().Database().ListProjection("held_notices")
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for key, value := range raw {
			other := item.Id
			if strings.HasPrefix(key, item.Id+"/") {
				other = owner.Id
			}
			if strings.HasSuffix(key, "/verdict") && strings.Contains(string(value), "person summary") && strings.Contains(string(value), "from "+other) {
				count++
			}
		}
		return count == 2
	})
	for _, receiver := range []string{item.Id, owner.Id} {
		if got := verdictNotices(t, f, receiver); len(got) != 0 {
			t.Fatalf("busy receiver was notified: %v", got)
		}
		call(t, f.Clients.Agents.AbortTurn, &v1.AbortTurnRequest{ItemId: receiver})
		eventually(t, "held notice delivered", func() bool { return len(verdictNotices(t, f, receiver)) > 0 })
		apitest.WaitIdle(t, f.Clients, receiver)
		notices := verdictNotices(t, f, receiver)
		if len(notices) != 1 {
			t.Fatalf("not joined: %v", notices)
		}
		if strings.Contains(notices[0], "from "+receiver) {
			t.Fatalf("own cause was notified: %s", notices[0])
		}
		other := item.Id
		if receiver == item.Id {
			other = owner.Id
		}
		for _, part := range []string{"from " + other, "person summary", revision, "item \""} {
			if !strings.Contains(notices[0], part) {
				t.Fatalf("missing %q: %s", part, notices[0])
			}
		}
	}
}
