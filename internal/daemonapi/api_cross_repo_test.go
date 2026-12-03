package daemonapi_test

import (
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/apitransport"
)

// An item's agent may file work in another repository. Owning that item
// does not let it merge the item into the other repository's integration
// branch, nor into its own item's branch, which lives in a separate store.
func TestCrossRepositoryDelegationsDoNotMerge(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	home := f.Repository(t, "home")
	other := f.Repository(t, "other")
	parent, _ := activeItem(t, f, home, "parent")
	asParent, _ := f.AgentClients(t, parent.Id)

	// Filing work in another repository takes a person's grant.
	refused(t, connect.CodePermissionDenied, asParent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: other, Title: "elsewhere"})
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + parent.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_REPOSITORY, Id: other}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	created := call(t, asParent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: other, Title: "elsewhere"}).Item
	if created.Owner != "item:"+parent.Id || created.Upstream != nil {
		t.Fatalf("cross-repository delegation should retain integration upstream: %v", created)
	}
	call(t, asParent.Items.SetItemState, &v1.SetItemStateRequest{ItemId: created.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, asParent, call(t, asParent.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: created.Id}).Job)
	path := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: created.Id}).Item.Checkout.Claim.Path
	if err := os.WriteFile(filepath.Join(path, "work.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	asCreated, _ := f.AgentClients(t, created.Id)
	for _, merger := range []*apitransport.Clients{asParent, asCreated} {
		refused(t, connect.CodePermissionDenied, merger.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: created.Id, Local: true})
	}
	refused(t, connect.CodeInvalidArgument, asParent.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: created.Id, Upstream: &v1.ItemUpstream{Target: &v1.ItemUpstream_ItemId{ItemId: parent.Id}}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: created.Id, Upstream: &v1.ItemUpstream{Target: &v1.ItemUpstream_ItemId{ItemId: parent.Id}}})
}
