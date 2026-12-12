package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
)

func TestMergeRequestConsentAndDefaults(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	source, checkout := activeItem(t, f, repo, "source")
	target, targetCheckout := activeItem(t, f, repo, "target")
	requester, _ := f.AgentClients(t, source.Id)
	merger, _ := f.AgentClients(t, target.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(target.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: source.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	workspacesWrite(t, checkout, "requested.txt", "requested\n")
	call(t, requester.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: source.Id, OperationId: "request", Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW, TargetBranch: target.Checkout.Branch, Message: "Proposed squash"})
	shown := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: source.Id})
	request := shown.Item.MergeRequest
	if request == nil || request.RevisionId == "" || request.Target.Branch != target.Checkout.Branch || request.Message != "Proposed squash" || request.Outdated {
		t.Fatalf("request: %v", request)
	}
	// Request consent does not cover another branch, even main's default grant.
	_, err := merger.Repositories.IntegrateItem(t.Context(), connect.NewRequest(&v1.IntegrateItemRequest{ItemId: source.Id, TargetBranch: "main", Local: true}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("wrong-target consent: %v", err)
	}
	// The proposed input, target and message are defaults; source message
	// access is enough because the request consents to this exact merge.
	job := apitest.Wait(t, merger, call(t, merger.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: source.Id, Local: true}).Job)
	if job.GetIntegration().RevisionId != request.RevisionId || job.GetIntegration().TargetBranch != target.Checkout.Branch {
		t.Fatal(job)
	}
	if got := git(t, targetCheckout.Claim.Path, "log", "-1", "--format=%s"); got != "Proposed squash" {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(targetCheckout.Claim.Path, "requested.txt")); err != nil {
		t.Fatal(err)
	}
	if got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: source.Id}).Item.MergeRequest; got != nil {
		t.Fatalf("merged request remains: %v", got)
	}
	intent := call(t, f.Clients.Reviews.GetReviewIntent, &v1.GetReviewIntentRequest{ItemId: source.Id, RevisionId: request.RevisionId})
	approved := false
	for _, approval := range intent.Approvals {
		if approval.Kind == v1.ApprovalKind_APPROVAL_KIND_APPROVE && approval.Actor == model.ItemPrincipal(target.Id) {
			approved = true
		}
	}
	if approved || intent.Approved {
		t.Fatalf("merge invented a verdict: %v", intent)
	}
}

func TestMergeRequestNoticeWaitsForRequestingTurn(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	owner, _ := activeItem(t, f, repo, "owner")
	startAgent(t, f, owner.Id)
	asOwner := accessRuntimeClients(t, f, owner.Id)
	child := call(t, asOwner.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "requesting child"}).Item
	defer logAgentFailure(t, f, owner.Id, child.Id)
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: child.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: child.Id}).Job)
	startAgent(t, f, child.Id)
	asChild := accessRuntimeClients(t, f, child.Id)
	checkout := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: child.Id}).Item.Checkout
	workspacesWrite(t, checkout, "request.txt", "request\n")
	accessSend(t, asOwner, &v1.SendMessageRequest{ItemId: child.Id, Text: "hold this turn"})
	eventually(t, "requesting turn busy", func() bool {
		return call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: child.Id}).Agent.Status == v1.AgentStatus_AGENT_STATUS_BUSY
	})
	noticed := func() bool {
		for _, message := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: owner.Id}).Messages {
			if text := messageText(message); strings.Contains(text, "requests merging") && strings.Contains(text, child.Id) {
				return true
			}
		}
		return false
	}
	call(t, asChild.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: child.Id, OperationId: "held-request", Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW})
	busyMerge := reposFinished(t, f, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: child.Id, Local: true}).Job)
	if busyMerge.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(busyMerge.Error, "wait for it to finish") || !strings.Contains(busyMerge.Error, "wi merge --request") || strings.Contains(busyMerge.Error, "run wi merge itself") {
		t.Fatalf("busy merge advice: %v", busyMerge)
	}
	if noticed() {
		t.Fatal("merge request reached owner during requesting turn")
	}
	call(t, f.Clients.Agents.AbortTurn, &v1.AbortTurnRequest{ItemId: child.Id})
	eventually(t, "settled request reaches owner", noticed)
}

func TestMergeRequestReadyOutdatedAndWithdrawal(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	item, checkout := activeItem(t, f, repo, "ready")
	requester := f.Clients
	workspacesWrite(t, checkout, "ready.txt", "ready\n")
	request := func(operation string) {
		call(t, requester.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item.Id, OperationId: operation, Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW})
	}
	check := func(ready, outdated bool) {
		t.Helper()
		shown := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id})
		if shown.Observation.ReadyToMerge != ready || shown.Item.MergeRequest == nil || shown.Item.MergeRequest.Outdated != outdated {
			t.Fatalf("observation/request: %v", shown)
		}
		// Ready to merge is the item's MERGE action, naming the revision.
		var merges []*v1.PendingAction
		for _, action := range shown.Observation.Actions {
			if action.Kind == v1.PendingActionKind_PENDING_ACTION_KIND_MERGE {
				merges = append(merges, action)
			}
		}
		if ready != (len(merges) == 1) || ready && (merges[0].Ref != shown.Item.MergeRequest.RevisionId || merges[0].Since == nil || !strings.Contains(merges[0].Summary, shown.Item.MergeRequest.RevisionId)) {
			t.Fatalf("merge action: %v", shown.Observation.Actions)
		}
		listed := call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{Order: v1.ListOrder_LIST_ORDER_ATTENTION})
		for _, row := range listed.Items {
			// Ready to merge needs attention like any other item, in its
			// rank, marked by its observation.
			if row.Id == item.Id && (row.Section == v1.ListSection_LIST_SECTION_READY_TO_MERGE || row.Observation.ReadyToMerge != ready || ready && (row.Section != v1.ListSection_LIST_SECTION_NEEDS_ATTENTION || !row.Observation.NeedsAttention)) {
				t.Fatalf("row disagrees: %v", row)
			}
		}
	}
	request("first-request")
	check(true, false)
	reviewsCapture(t, f, item.Id, checkout.Claim, "same-content")
	check(true, false)
	workspacesWrite(t, checkout, "ready.txt", "changed\n")
	check(true, false) // No checkout scan on show or list.
	reviewsCapture(t, f, item.Id, checkout.Claim, "changed-content")
	check(false, true)
	job := reposFinished(t, f, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: item.Id, RevisionId: "r1", Local: true}).Job)
	if job.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(job.Error, "revision") {
		t.Fatalf("outdated merge: %v", job)
	}
	// Even the item's own agent cannot withdraw another principal's consent.
	other, _ := f.AgentClients(t, item.Id)
	if _, err := other.Reviews.SetReviewIntent(t.Context(), connect.NewRequest(&v1.SetReviewIntentRequest{ItemId: item.Id, OperationId: "other-withdraw", Kind: v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_REQUEST})); err == nil {
		t.Fatal("another actor withdrew requester's request")
	}
	call(t, requester.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item.Id, OperationId: "withdraw", Kind: v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_REQUEST})
	shown := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id})
	if shown.Item.MergeRequest != nil || shown.Observation.ReadyToMerge || len(shown.Observation.Actions) != 0 {
		t.Fatal(shown)
	}
	// Manage permits withdrawing another principal\'s request, preserving actor identity.
	call(t, other.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item.Id, OperationId: "agent-request", Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW})
	call(t, f.Clients.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: item.Id, OperationId: "manager-withdraw", Kind: v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_REQUEST})
	if got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item.MergeRequest; got != nil {
		t.Fatal(got)
	}
	request("stale-request")
	workspacesWrite(t, checkout, "ready.txt", "new owner merge\n")
	// Even before another automatic capture, a plain merge checks exact content
	// and falls back to merging the owner\'s current work.
	merged := apitest.Wait(t, f.Clients, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: item.Id, Local: true}).Job)
	if merged.GetIntegration() == nil {
		t.Fatal(merged)
	}
}
