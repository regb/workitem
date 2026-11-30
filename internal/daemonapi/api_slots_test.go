package daemonapi_test

import (
	"sync"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// Items of one repository given checkouts at once each get a slot of their
// own: two never share one, on its branch or another's.
func TestConcurrentCheckoutsGetSlotsOfTheirOwn(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repository := f.Repository(t, "test")
	// Released slots exist, so concurrent starts compete for reused ones as
	// well as new ones.
	for _, title := range []string{"warm 1", "warm 2"} {
		item, _ := activeItem(t, f, repository, title)
		call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: item.Id})
	}
	const count = 6
	ids := make([]string, count)
	for i := range ids {
		item := newItem(t, f, repository, "concurrent")
		call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
		ids[i] = item.Id
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ensured := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: id})
			apitest.Wait(t, f.Clients, ensured.Job)
		}()
	}
	wg.Wait()
	slots := map[string]string{}
	for _, id := range ids {
		item := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: id}).Item
		path := item.GetCheckout().GetClaim().GetPath()
		if path == "" {
			t.Fatalf("%s has no checkout: %v", id, item.Checkout)
		}
		if other, taken := slots[path]; taken {
			t.Fatalf("%s and %s share %s", other, id, path)
		}
		slots[path] = id
		status := call(t, f.Clients.Workspaces.GetWorkspace, &v1.GetWorkspaceRequest{ItemId: id})
		if branch := status.GetGit().GetCurrentBranch(); branch != "" && branch != item.GetCheckout().GetBranch() {
			t.Fatalf("%s's checkout is on %s, not %s", id, branch, item.GetCheckout().GetBranch())
		}
	}
}
