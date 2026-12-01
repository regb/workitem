package daemonapi_test

import (
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
)

// An item's agent sees and files work in its own repository. Any other
// repository it sees, reads or files work in only by a grant: view to see
// and read it, write to file items there. It passes view down to its
// delegations, never write.
func TestRepositoryAccess(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	home := f.Repository(t, "home")
	other := f.Repository(t, "other")
	parent, _ := activeItem(t, f, home, "parent")
	asParent, _ := f.AgentClients(t, parent.Id)
	onRepo := func(id string) *v1.AccessTarget {
		return &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_REPOSITORY, Id: id}
	}
	visible := func() []string {
		var ids []string
		for _, r := range call(t, asParent.Repositories.ListRepositories, &v1.ListRepositoriesRequest{}).Repositories {
			ids = append(ids, r.Id)
		}
		return ids
	}

	if got := visible(); len(got) != 1 || got[0] != home {
		t.Fatalf("an agent sees %v, want only its repository", got)
	}
	call(t, asParent.Repositories.GetRepository, &v1.GetRepositoryRequest{RepositoryId: home})
	call(t, asParent.Repositories.ListRepositoryFiles, &v1.ListRepositoryFilesRequest{RepositoryId: home})
	err := refused(t, connect.CodePermissionDenied, asParent.Repositories.GetRepository, &v1.GetRepositoryRequest{RepositoryId: other})
	if !strings.Contains(err.Error(), "--on-repo "+other) {
		t.Fatalf("the refusal names no grant: %v", err)
	}
	refused(t, connect.CodePermissionDenied, asParent.Repositories.SearchRepositoryFiles, &v1.SearchRepositoryFilesRequest{RepositoryId: other, Query: "x"})
	refused(t, connect.CodePermissionDenied, asParent.Repositories.SyncRepository, &v1.SyncRepositoryRequest{RepositoryId: other})
	refused(t, connect.CodePermissionDenied, asParent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: other, Title: "elsewhere"})
	child := call(t, asParent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: home, Title: "sibling work"}).Item

	// A person's view grant shows the repository; filing still needs write.
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(parent.Id), Target: onRepo(other), Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(parent.Id), Target: onRepo(other), Level: v1.AccessLevel_ACCESS_LEVEL_VIEW})
	if got := visible(); len(got) != 2 {
		t.Fatalf("a view grant shows %v", got)
	}
	call(t, asParent.Repositories.GetRepository, &v1.GetRepositoryRequest{RepositoryId: other})
	refused(t, connect.CodePermissionDenied, asParent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: other, Title: "elsewhere"})
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(parent.Id), Target: onRepo(other), Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	call(t, asParent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: other, Title: "elsewhere"})

	// The agent passes view down to its delegation, not write, and grants
	// nothing to an item it did not delegate.
	call(t, asParent.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(child.Id), Target: onRepo(other), Level: v1.AccessLevel_ACCESS_LEVEL_VIEW})
	refused(t, connect.CodePermissionDenied, asParent.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(child.Id), Target: onRepo(other), Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	stranger := newItem(t, f, home, "stranger")
	refused(t, connect.CodePermissionDenied, asParent.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(stranger.Id), Target: onRepo(other), Level: v1.AccessLevel_ACCESS_LEVEL_VIEW})
	asChild, _ := f.AgentClients(t, child.Id)
	call(t, asChild.Repositories.GetRepository, &v1.GetRepositoryRequest{RepositoryId: other})
	refused(t, connect.CodePermissionDenied, asChild.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: other, Title: "not yours"})

	// People are not limited.
	if got := call(t, f.Clients.Repositories.ListRepositories, &v1.ListRepositoriesRequest{}).Repositories; len(got) != 2 {
		t.Fatalf("the operator sees %d repositories", len(got))
	}
}
