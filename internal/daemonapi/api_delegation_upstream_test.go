package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

func TestDelegationUpstreamDefaults(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "delegations")
	parent, checkout := activeItem(t, f, repo, "Parent")
	initial := parent.CreatedFromCommit
	git(t, checkout.Claim.Path, "commit", "--allow-empty", "-m", "parent advances")
	head := git(t, checkout.Claim.Path, "rev-parse", "HEAD")
	git(t, checkout.Claim.Path, "branch", "develop")
	other := newItem(t, f, repo, "Other upstream")
	agent, _ := f.AgentClients(t, parent.Id)

	for _, tc := range []struct {
		name, base, item, branch, commit string
		upstream                         *v1.ItemUpstream
	}{
		{name: "omitted", item: parent.Id, commit: head},
		{name: "explicit integration", upstream: &v1.ItemUpstream{}, commit: initial},
		{name: "explicit item", upstream: parentUpstream(other.Id), item: other.Id, commit: initial},
		{name: "explicit branch", upstream: branchUpstream("develop"), branch: "develop", commit: head},
		{name: "explicit base", base: "main", item: parent.Id, commit: initial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			child := call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: tc.name, Base: tc.base, Upstream: tc.upstream}).Item
			if child.Owner != "item:"+parent.Id || child.Upstream.GetItemId() != tc.item || child.Upstream.GetBranch() != tc.branch || child.CreatedFromCommit != tc.commit {
				t.Fatalf("delegation: %v; want upstream item=%q branch=%q base=%s", child, tc.item, tc.branch, tc.commit)
			}
			if tc.item == "" && tc.branch == "" && child.Upstream != nil {
				t.Fatalf("integration default should be unrecorded: %v", child.Upstream)
			}
		})
	}
	// A person's creation does not inherit an upstream from ownership.
	personal := newItem(t, f, repo, "Person-created")
	personal = call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: personal.Id, Owner: "item:" + parent.Id}).Item
	if personal.Upstream != nil || personal.CreatedFromCommit != initial {
		t.Fatalf("person-created item: %v", personal)
	}
	// A backlog caller has no branch yet; its immutable starting commit wins.
	backlogAgent, _ := f.AgentClients(t, other.Id)
	git(t, checkout.Claim.Path, "update-ref", "refs/heads/main", head)
	planned := call(t, backlogAgent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Planned delegation"}).Item
	if planned.Upstream.GetItemId() != other.Id || planned.CreatedFromCommit != other.CreatedFromCommit {
		t.Fatalf("backlog delegation: %v", planned)
	}
}

func TestDefaultDelegationMergesIntoOwnerWithoutIntegrationGrant(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "merge-delegation")
	parent, checkout := activeItem(t, f, repo, "Parent")
	agent, _ := f.AgentClients(t, parent.Id)
	child := call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Child"}).Item
	if child.Upstream.GetItemId() != parent.Id {
		t.Fatalf("default upstream: %v", child)
	}
	call(t, agent.Items.SetItemState, &v1.SetItemStateRequest{ItemId: child.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, agent, call(t, agent.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: child.Id}).Job)
	child = call(t, agent.Items.GetItem, &v1.GetItemRequest{ItemId: child.Id}).Item
	if err := os.WriteFile(filepath.Join(child.Checkout.Claim.Path, "child.txt"), []byte("child\n"), 0600); err != nil {
		t.Fatal(err)
	}
	merged := apitest.Wait(t, agent, call(t, agent.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: child.Id, Local: true}).Job)
	if merged.GetIntegration().TargetBranch != parent.Checkout.Branch {
		t.Fatalf("merge target: %v", merged)
	}
	if got := git(t, checkout.Claim.Path, "show", "HEAD:child.txt"); got != "child" {
		t.Fatalf("child work missing from parent: %s", got)
	}
	if got := git(t, checkout.Claim.Path, "rev-parse", "main"); got != parent.CreatedFromCommit {
		t.Fatal("child merge moved integration")
	}
	_, err := agent.Repositories.IntegrateItem(t.Context(), connect.NewRequest(&v1.IntegrateItemRequest{ItemId: parent.Id, Local: true}))
	if connect.CodeOf(err) != connect.CodePermissionDenied || !strings.Contains(err.Error(), "wi merge --request") {
		t.Fatalf("parent self-merge must request integration: %v", err)
	}
	call(t, agent.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: parent.Id, OperationId: "request-parent", Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW})
	request := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: parent.Id}).Item.MergeRequest
	if request == nil || request.Target.Branch != "main" {
		t.Fatalf("integration request: %v", request)
	}
	apitest.Wait(t, f.Clients, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: parent.Id, Local: true}).Job)
	if got := git(t, checkout.Claim.Path, "show", "main:child.txt"); got != "child" {
		t.Fatalf("parent request did not integrate child work: %s", got)
	}
}
