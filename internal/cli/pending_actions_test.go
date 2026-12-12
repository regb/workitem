package cli

import (
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/app"
)

// Each action kind shows one marker in a list row; a reply shows as a bold
// title (unread without color), and an idle agent shows nothing.
func TestListMarksEachActionKindOnce(t *testing.T) {
	item := app.WorkListItem{Unread: true, Actions: []string{"reply", "access", "question", "access", "merge"}, Labels: []string{"backend"}}
	if got := strings.Join(listLabelMarkers(item, false), ","); got != "unread,access request,question,ready to merge,backend" {
		t.Fatalf("markers without color: %s", got)
	}
	if got := strings.Join(listLabelMarkers(item, true), ","); got != "access request,question,ready to merge,backend" {
		t.Fatalf("markers with color: %s", got)
	}
	if got := listLabelMarkers(app.WorkListItem{}, false); len(got) != 0 {
		t.Fatalf("an idle row is marked: %v", got)
	}
	// An older daemon only says ready_to_merge.
	if got := strings.Join(listLabelMarkers(app.WorkListItem{ReadyToMerge: true}, false), ","); got != "ready to merge" {
		t.Fatalf("older daemon: %s", got)
	}
}

// wi show lists each action with the command that performs it.
func TestShowListsActionsWithTheirCommands(t *testing.T) {
	var out strings.Builder
	renderActions(&out, "A", []*v1.PendingAction{
		{Kind: v1.PendingActionKind_PENDING_ACTION_KIND_REPLY, Summary: "unread reply"},
		{Kind: v1.PendingActionKind_PENDING_ACTION_KIND_MERGE, Summary: "merge r2 into main", Ref: "r2"},
		{Kind: v1.PendingActionKind_PENDING_ACTION_KIND_QUESTION, Summary: "asks a question"},
		{Kind: v1.PendingActionKind_PENDING_ACTION_KIND_ACCESS, Summary: "view access to item B", Ref: "B", AccessLevel: v1.AccessLevel_ACCESS_LEVEL_VIEW},
	})
	for _, want := range []string{"Actions:", "reply     unread reply: wi attention read A", "merge     merge r2 into main: wi merge --item A", "question  asks a question: wi agent answer --item A", "access    view access to item B: wi access grant --item A --on B --level view --for 1h, or wi access dismiss --item A --on B"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	renderActions(&out, "A", nil)
	if out.Len() != 0 {
		t.Fatalf("no actions printed %q", out.String())
	}
}

// An access request shows in wi list and wi show, and wi access requests and
// wi access dismiss read and clear it.
func TestClientAccessRequestAction(t *testing.T) {
	f := newClientFixture(t)
	asker := f.create(t, "Asker")
	wanted := f.create(t, "Wanted")
	ctx := t.Context()
	if _, err := f.api.Clients.Items.SetItemState(ctx, connect.NewRequest(&v1.SetItemStateRequest{ItemId: asker.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})); err != nil {
		t.Fatal(err)
	}
	agent, _ := f.api.AgentClients(t, asker.Id)
	if _, err := agent.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: wanted.Id})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("refusal: %v", err)
	}
	if out := f.run(t, "list", "--no-agent"); !strings.Contains(out, "access request") {
		t.Fatal(out)
	}
	if out := f.run(t, "show", asker.Id); !strings.Contains(out, "access    view access to item \"Wanted\"") || !strings.Contains(out, "wi access grant --item "+asker.Id+" --on "+wanted.Id+" --level view") {
		t.Fatal(out)
	}
	if out := f.run(t, "access", "requests"); !strings.Contains(out, "asks view on item "+wanted.Id) {
		t.Fatal(out)
	}
	f.run(t, "access", "dismiss", "--item", asker.Id, "--on", wanted.Id)
	if out := f.run(t, "show", asker.Id); strings.Contains(out, "Actions:") {
		t.Fatal(out)
	}
	if out := f.run(t, "access", "requests"); !strings.Contains(out, "No access requests.") {
		t.Fatal(out)
	}
}
