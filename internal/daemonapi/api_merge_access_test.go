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

func TestMergeRequiresWriteOnSourceAndResolvedTarget(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	source, checkout := activeItem(t, f, repo, "source")
	target, _ := activeItem(t, f, repo, "target")
	stranger := newItem(t, f, repo, "stranger")
	own, _ := f.AgentClients(t, source.Id)
	other, _ := f.AgentClients(t, stranger.Id)
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(checkout.Claim.Path, name), []byte(name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	denied := func(clientsCall func() error) {
		t.Helper()
		if err := clientsCall(); connect.CodeOf(err) != connect.CodePermissionDenied || !strings.Contains(err.Error(), "write") {
			t.Fatalf("want write refusal, got %v", err)
		}
	}
	grant := func(item string) {
		t.Helper()
		call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(source.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: item}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	}
	merge := func(branch string) {
		t.Helper()
		apitest.Wait(t, own, call(t, own.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: source.Id, TargetBranch: branch, Local: true}).Job)
	}

	// An unrelated caller cannot commit or rebase the source, even with the
	// repository's default permission to move main.
	denied(func() error {
		_, err := other.Repositories.IntegrateItem(t.Context(), connect.NewRequest(&v1.IntegrateItemRequest{ItemId: source.Id, Local: true}))
		return err
	})
	// The own agent may not merge itself into main by default: it is told to
	// request the merge. A repository granting every agent write on main
	// lets it.
	write("main-work.txt")
	if _, err := own.Repositories.IntegrateItem(t.Context(), connect.NewRequest(&v1.IntegrateItemRequest{ItemId: source.Id, Local: true})); connect.CodeOf(err) != connect.CodePermissionDenied || !strings.Contains(err.Error(), "wi merge --request") {
		t.Fatalf("self-merge into main without write: %v", err)
	}
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:*", Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_BRANCH, Id: "main", RepositoryId: repo}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	merge("")
	git(t, checkout.Claim.Path, "branch", "develop")
	denied(func() error {
		_, err := own.Repositories.IntegrateItem(t.Context(), connect.NewRequest(&v1.IntegrateItemRequest{ItemId: source.Id, TargetBranch: "develop", Local: true}))
		return err
	})

	// A branch grant cannot bypass the item that owns that branch.
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(source.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_BRANCH, Id: target.Checkout.Branch, RepositoryId: repo}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	for _, branch := range []string{target.Checkout.Branch, "refs/heads/" + target.Checkout.Branch} {
		denied(func() error {
			_, err := own.Repositories.IntegrateItem(t.Context(), connect.NewRequest(&v1.IntegrateItemRequest{ItemId: source.Id, TargetBranch: branch, Local: true}))
			return err
		})
	}
	// The same item permission is needed when the target comes from upstream.
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: source.Id, Upstream: &v1.ItemUpstream{Target: &v1.ItemUpstream_ItemId{ItemId: target.Id}}})
	denied(func() error {
		_, err := own.Repositories.IntegrateItem(t.Context(), connect.NewRequest(&v1.IntegrateItemRequest{ItemId: source.Id, Local: true}))
		return err
	})
	grant(target.Id)
	write("target-work.txt")
	merge("")
}
