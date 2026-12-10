package daemonapi_test

import (
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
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
	withDelegations := call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{IncludeDelegations: true})
	if withDelegations.DeepWorkActive != 1 || len(withDelegations.Items) != 3 {
		t.Fatal(withDelegations)
	}
}

func TestListIncludesOnlyVisibleDelegations(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo, other := f.Repository(t, "home"), f.Repository(t, "other")
	parent := newItem(t, f, repo, "parent")
	child := newItem(t, f, repo, "child")
	stranger := newItem(t, f, repo, "stranger")
	private := newItem(t, f, other, "private")
	for id, owner := range map[string]string{child.Id: parent.Id, private.Id: stranger.Id} {
		call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: id, Owner: model.ItemPrincipal(owner)})
	}
	agent, _ := f.AgentClients(t, parent.Id)
	operator := f.Clients.Items
	req := &v1.ListItemsRequest{Order: v1.ListOrder_LIST_ORDER_CREATED}
	assertIDs := func(result *v1.ListItemsResponse, want ...string) {
		t.Helper()
		var ids []string
		for _, row := range result.Items {
			ids = append(ids, row.Id)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("listed %v, want %v", ids, want)
		}
	}
	assertIDs(call(t, operator.ListItems, req), parent.Id, stranger.Id)
	assertIDs(call(t, agent.Items.ListItems, req), parent.Id)
	req.IncludeDelegations = true
	assertIDs(call(t, operator.ListItems, req), parent.Id, child.Id, stranger.Id, private.Id)
	req.PageSize = 2
	result := call(t, agent.Items.ListItems, req)
	assertIDs(result, parent.Id, child.Id)
	if result.NextPageToken != "" {
		t.Fatalf("visibility must be filtered before paging, got token %q", result.NextPageToken)
	}
	req.RepositoryIds = []string{other}
	assertIDs(call(t, agent.Items.ListItems, req))
	assertIDs(call(t, operator.ListItems, req), private.Id)
	req.RepositoryIds = []string{repo}
	assertIDs(call(t, agent.Items.ListItems, req), parent.Id, child.Id)

	req.Owner = model.ItemPrincipal(parent.Id)
	refused(t, connect.CodeInvalidArgument, operator.ListItems, req)
	req.IncludeDelegations = false
	assertIDs(call(t, operator.ListItems, req), child.Id)
	req.PageToken = "!"
	refused(t, connect.CodeInvalidArgument, operator.ListItems, req)
}

func TestListClosedLimitKeepsTheMostRecentlyUpdatedInAnyOrder(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "home")
	var ids []string
	for _, title := range []string{"first", "second", "third"} {
		ids = append(ids, newItem(t, f, repo, title).Id)
	}
	// Closed in creation order: the oldest is the least recently updated, so
	// a cap applied after sorting by creation would keep it.
	for _, id := range ids {
		call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: id, State: v1.ItemState_ITEM_STATE_CLOSED, Resolution: v1.Resolution_RESOLUTION_COMPLETED})
		time.Sleep(10 * time.Millisecond)
	}
	for order, want := range map[v1.ListOrder][]string{
		v1.ListOrder_LIST_ORDER_CREATED:      {ids[1], ids[2]},
		v1.ListOrder_LIST_ORDER_CREATED_DESC: {ids[2], ids[1]},
		v1.ListOrder_LIST_ORDER_UPDATED:      {ids[2], ids[1]},
		v1.ListOrder_LIST_ORDER_ATTENTION:    {ids[2], ids[1]},
	} {
		listed := call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{States: []v1.ItemState{v1.ItemState_ITEM_STATE_CLOSED}, ClosedLimit: 2, Order: order})
		var got []string
		for _, row := range listed.Items {
			got = append(got, row.Id)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%v listed %v, want %v", order, got, want)
		}
	}
}
