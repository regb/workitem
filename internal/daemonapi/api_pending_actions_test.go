package daemonapi_test

import (
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/types/known/timestamppb"

	"connectrpc.com/connect"
)

// actionsOf returns an item's pending actions of kind, as GetItem and an
// attention-ordered ListItems both show them, after checking they agree.
func actionsOf(t *testing.T, f *apitest.Fixture, itemID string, kind v1.PendingActionKind) (*v1.ItemObservation, []*v1.PendingAction) {
	t.Helper()
	shown := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: itemID}).Observation
	var out []*v1.PendingAction
	for _, action := range shown.Actions {
		if action.Kind == kind {
			out = append(out, action)
		}
	}
	for _, row := range call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{Order: v1.ListOrder_LIST_ORDER_ATTENTION, IncludeDelegations: true}).Items {
		if row.Id == itemID && len(row.Observation.Actions) != len(shown.Actions) {
			t.Fatalf("list and show disagree: %v / %v", row.Observation.Actions, shown.Actions)
		}
	}
	return shown, out
}

// hasAction reports an item showing an action of kind.
func hasAction(t *testing.T, f *apitest.Fixture, itemID string, kind v1.PendingActionKind) bool {
	t.Helper()
	for _, action := range call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: itemID}).Observation.Actions {
		if action.Kind == kind {
			return true
		}
	}
	return false
}

// waitOn puts an item in WAITING until tomorrow.
func waitOn(t *testing.T, f *apitest.Fixture, itemID string) {
	t.Helper()
	call(t, f.Clients.Items.AddBlocker, &v1.AddBlockerRequest{ItemId: itemID, Kind: v1.BlockerKind_BLOCKER_KIND_TIME, Until: timestamppb.New(time.Now().Add(24 * time.Hour))})
}

// A reply to read and a question to answer are actions: each appears, makes
// even a waiting item need attention, and clears once done.
func TestReplyAndQuestionActions(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	item, _ := activeItem(t, f, repo, "asking")
	startAgent(t, f, item.Id)
	reply := v1.PendingActionKind_PENDING_ACTION_KIND_REPLY
	question := v1.PendingActionKind_PENDING_ACTION_KIND_QUESTION

	call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item.Id, Text: "hello"})
	eventually(t, "an unread reply", func() bool { return hasAction(t, f, item.Id, reply) })
	apitest.WaitIdle(t, f.Clients, item.Id)
	o, replies := actionsOf(t, f, item.Id, reply)
	if len(replies) != 1 || replies[0].Since == nil || replies[0].Summary == "" || !o.NeedsAttention {
		t.Fatalf("reply action: %v", o)
	}
	call(t, f.Clients.Items.MarkRead, &v1.MarkReadRequest{ItemId: item.Id})
	if hasAction(t, f, item.Id, reply) {
		t.Fatal("a read reply is still an action")
	}

	// Waiting, the item needs no attention for its idle agent, but does
	// for a question.
	waitOn(t, f, item.Id)
	if o := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Observation; o.NeedsAttention || len(o.Actions) != 0 {
		t.Fatalf("waiting idle item: %v", o)
	}
	call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item.Id, Text: "please ask me something"})
	eventually(t, "a question", func() bool { return hasAction(t, f, item.Id, question) })
	o, asked := actionsOf(t, f, item.Id, question)
	if len(asked) != 1 || asked[0].Summary == "" || !o.NeedsAttention {
		t.Fatalf("question on a waiting item: %v", o)
	}
	section := v1.ListSection_LIST_SECTION_UNSPECIFIED
	for _, row := range call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{Order: v1.ListOrder_LIST_ORDER_ATTENTION}).Items {
		if row.Id == item.Id {
			section = row.Section
		}
	}
	if section != v1.ListSection_LIST_SECTION_NEEDS_ATTENTION {
		t.Fatalf("a waiting item with a question is in %v", section)
	}
	pending := agentsSnapshot(t, f, item.Id).Question
	call(t, f.Clients.Agents.AnswerQuestion, &v1.AnswerQuestionRequest{ItemId: item.Id, ToolCallId: pending.Id, Answers: map[string]string{"Which color?": "Blue"}})
	apitest.WaitIdle(t, f.Clients, item.Id)
	eventually(t, "the question to clear", func() bool { return !hasAction(t, f, item.Id, question) })
}

// Access an agent was refused is its person-owned item's action, until it is
// granted, dismissed, or the item it wanted closes; a waiting item needs
// attention for it.
func TestAccessActions(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	asker, _ := activeItem(t, f, repo, "asker")
	wanted := newItem(t, f, repo, "wanted").Id
	other := newItem(t, f, repo, "other").Id
	agent, _ := f.AgentClients(t, asker.Id)
	access := v1.PendingActionKind_PENDING_ACTION_KIND_ACCESS
	waitOn(t, f, asker.Id)
	if o := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: asker.Id}).Observation; o.NeedsAttention || len(o.Actions) != 0 {
		t.Fatalf("before any refusal: %v", o)
	}

	refused(t, connect.CodePermissionDenied, agent.Items.AddNote, &v1.AddNoteRequest{ItemId: wanted, Text: "hello"})
	o, actions := actionsOf(t, f, asker.Id, access)
	if len(actions) != 1 || actions[0].Ref != wanted || actions[0].AccessLevel != v1.AccessLevel_ACCESS_LEVEL_MESSAGE || actions[0].Since == nil || !strings.Contains(actions[0].Summary, "message access") || !strings.Contains(actions[0].Summary, "wanted") || !o.NeedsAttention {
		t.Fatalf("access action: %v", o)
	}
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(asker.Id), Target: itemAccessTarget(wanted), Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	if o, actions := actionsOf(t, f, asker.Id, access); len(actions) != 0 || o.NeedsAttention {
		t.Fatalf("after granting: %v", o)
	}

	refused(t, connect.CodePermissionDenied, agent.Items.GetItem, &v1.GetItemRequest{ItemId: other})
	if !hasAction(t, f, asker.Id, access) {
		t.Fatal("a second refusal is no action")
	}
	call(t, f.Clients.Items.DismissAccessRequest, &v1.DismissAccessRequestRequest{Subject: model.ItemPrincipal(asker.Id), ItemId: other})
	if hasAction(t, f, asker.Id, access) {
		t.Fatal("a dismissed request is still an action")
	}

	refused(t, connect.CodePermissionDenied, agent.Items.GetItem, &v1.GetItemRequest{ItemId: other})
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: other, State: v1.ItemState_ITEM_STATE_CLOSED, Resolution: v1.Resolution_RESOLUTION_ABANDONED})
	if hasAction(t, f, asker.Id, access) {
		t.Fatal("a request on a closed item is still an action")
	}
	if left := call(t, f.Clients.Items.ListAccessRequests, &v1.ListAccessRequestsRequest{}).Requests; len(left) != 0 {
		t.Fatalf("requests left: %v", left)
	}
}

// A delegation's refusals go to its owner's agent: they are no action of
// the delegation.
func TestADelegationsRefusalIsNoAction(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	owner, _ := activeItem(t, f, repo, "owner")
	asOwner, _ := f.AgentClients(t, owner.Id)
	child := call(t, asOwner.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "child"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: child.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	wanted := newItem(t, f, repo, "wanted").Id
	asChild, _ := f.AgentClients(t, child.Id)
	refused(t, connect.CodePermissionDenied, asChild.Items.GetItem, &v1.GetItemRequest{ItemId: wanted})
	if len(call(t, f.Clients.Items.ListAccessRequests, &v1.ListAccessRequestsRequest{}).Requests) != 1 {
		t.Fatal("the refusal was not recorded")
	}
	if hasAction(t, f, child.Id, v1.PendingActionKind_PENDING_ACTION_KIND_ACCESS) {
		t.Fatal("a delegation's refusal is its action")
	}
}
