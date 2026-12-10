package daemonapi_test

import (
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

func TestItemAboutRevisionPersistenceAndVisibleOpenList(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "about")
	target, checkout := activeItem(t, f, repo, "Target")
	if target.About != nil {
		t.Fatalf("ordinary item has about: %v", target.About)
	}
	actor, _ := f.AgentClients(t, target.Id)
	use := &v1.PromptTemplateUse{Inline: "---\ntitle: Follow-up\n---\nCheck {{target.id}}"}
	first := reviewsCapture(t, f, target.Id, checkout.Claim, "initial-capture")
	created := call(t, actor.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use, RequestId: "about-head"}).Item
	if created.About.GetItemId() != target.Id || created.About.GetRevision() != first.Revision.Id || created.CreatedFromCommit != first.Revision.Commit {
		t.Fatalf("captured revision: %v", created)
	}
	// A retry must keep its creation context even after the target gets a revision.
	reviewsCapture(t, f, target.Id, checkout.Claim, "later-capture")
	retry := call(t, actor.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use, RequestId: "about-head"}).Item
	if retry.Id != created.Id || retry.About.GetRevision() != first.Revision.Id {
		t.Fatalf("retry changed about: %v", retry)
	}
	title := "Edited follow-up"
	updated := call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: created.Id, Title: &title}).Item
	if updated.About.GetItemId() != target.Id || updated.About.GetRevision() != first.Revision.Id {
		t.Fatalf("update lost about: %v", updated)
	}
	outsider := newItem(t, f, repo, "Outsider")
	other, _ := f.AgentClients(t, outsider.Id)
	for _, include := range []bool{false, true} {
		req := &v1.ListItemsRequest{AboutItemId: target.Id, IncludeDelegations: include}
		list := call(t, f.Clients.Items.ListItems, req).Items
		if len(list) != 1 || list[0].Id != created.Id {
			t.Fatalf("open about list must include only matching delegations with include_delegations=%t: %v", include, list)
		}
		if list := call(t, other.Items.ListItems, req).Items; len(list) != 0 {
			t.Fatalf("about list leaked invisible items with include_delegations=%t: %v", include, list)
		}
	}
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: created.Id, State: v1.ItemState_ITEM_STATE_CLOSED, Resolution: v1.Resolution_RESOLUTION_COMPLETED})
	if list := call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{AboutItemId: target.Id}).Items; len(list) != 0 {
		t.Fatalf("closed item in open about list: %v", list)
	}
	closed := call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{AboutItemId: target.Id, States: []v1.ItemState{v1.ItemState_ITEM_STATE_CLOSED}}).Items
	if len(closed) != 1 || closed[0].Id != created.Id {
		t.Fatalf("explicit closed about list: %v", closed)
	}
}
