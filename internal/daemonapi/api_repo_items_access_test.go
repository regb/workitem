package daemonapi_test

import (
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/proto"
)

// A planner granted control on every item in one repository steers that
// repository's items, existing and new, and no others. It is a person's grant.
func TestEveryItemInARepository(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	biskoui := f.Repository(t, "biskoui")
	other := f.Repository(t, "other")
	planner := newItem(t, f, other, "planner")
	asPlanner, _ := f.AgentClients(t, planner.Id)
	before := newItem(t, f, biskoui, "before")
	elsewhere := newItem(t, f, other, "elsewhere")
	scope := &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM, RepositoryId: biskoui}
	edit := func(item string) error {
		_, err := asPlanner.Items.UpdateItem(t.Context(), connect.NewRequest(&v1.UpdateItemRequest{ItemId: item, Title: proto.String("renamed")}))
		return err
	}

	if connect.CodeOf(edit(before.Id)) != connect.CodePermissionDenied {
		t.Fatal("edited before the grant")
	}
	refused(t, connect.CodePermissionDenied, asPlanner.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(planner.Id), Target: scope, Level: v1.AccessLevel_ACCESS_LEVEL_CONTROL})
	refused(t, connect.CodeNotFound, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(planner.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM, RepositoryId: "01M8000000000000000000000Z"}, Level: v1.AccessLevel_ACCESS_LEVEL_CONTROL})
	granted := call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(planner.Id), Target: scope, Level: v1.AccessLevel_ACCESS_LEVEL_CONTROL}).Entry
	if granted.Target.RepositoryId != biskoui {
		t.Fatalf("entry: %v", granted)
	}
	after := newItem(t, f, biskoui, "after")
	for _, item := range []string{before.Id, after.Id} {
		if err := edit(item); err != nil {
			t.Fatalf("control on %s: %v", item, err)
		}
	}
	if connect.CodeOf(edit(elsewhere.Id)) != connect.CodePermissionDenied {
		t.Fatal("the grant reached another repository")
	}
	// Item access does not imply filing work in the repository.
	refused(t, connect.CodePermissionDenied, asPlanner.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: biskoui, Title: "new"})
	// An unscoped grant is a separate entry, and both can be revoked.
	everywhere := call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(planner.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM}, Level: v1.AccessLevel_ACCESS_LEVEL_VIEW}).Entry
	if everywhere.Id == granted.Id {
		t.Fatal("scoped and unscoped grants share an entry")
	}
	call(t, f.Clients.Items.RevokeAccess, &v1.RevokeAccessRequest{EntryId: granted.Id})
	if connect.CodeOf(edit(after.Id)) != connect.CodePermissionDenied {
		t.Fatal("control outlived its revocation")
	}
}
