package daemonapi_test

import (
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/proto"
)

func TestListIncludesRegistryNamesAndVisibleCapacity(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "registry-name")
	active := newItem(t, f, repo, "active deep work")
	hidden := newItem(t, f, repo, "another active deep item")
	backlog := newItem(t, f, repo, "backlog")
	for _, id := range []string{active.Id, hidden.Id} {
		call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: id, DeepWork: proto.Bool(true)})
		call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	}
	// Capacity is independent of states, labels, repository filters and pages.
	listed := call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{States: []v1.ItemState{v1.ItemState_ITEM_STATE_BACKLOG}, PageSize: 1})
	if listed.DeepWorkActive != 2 || len(listed.Items) != 1 || listed.Items[0].Id != backlog.Id || listed.Items[0].RepositoryName != "registry-name" {
		t.Fatal(listed)
	}
	clients, _ := f.AgentClients(t, active.Id)
	private := call(t, clients.Items.ListItems, &v1.ListItemsRequest{States: []v1.ItemState{v1.ItemState_ITEM_STATE_BACKLOG}})
	if private.DeepWorkActive != 1 || len(private.Items) != 0 {
		t.Fatalf("capacity leaked invisible items: %v", private)
	}
	// Delegated items do not consume the top-level capacity indicator, just as
	// the former unfiltered default list omitted them.
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: hidden.Id, Owner: "item:" + active.Id})
	listed = call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{})
	if listed.DeepWorkActive != 1 {
		t.Fatal(listed)
	}
}
