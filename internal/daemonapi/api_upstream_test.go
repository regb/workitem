package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

func branchUpstream(branch string) *v1.ItemUpstream {
	return &v1.ItemUpstream{Target: &v1.ItemUpstream_Branch{Branch: branch}}
}
func parentUpstream(id string) *v1.ItemUpstream {
	return &v1.ItemUpstream{Target: &v1.ItemUpstream_ItemId{ItemId: id}}
}

func TestConcurrentUpstreamEditsCannotCreateACycle(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "cycles")
	a := newItem(t, f, repo, "A")
	b := newItem(t, f, repo, "B")
	var wg sync.WaitGroup
	errors := make(chan error, 2)
	for _, pair := range [][2]string{{a.Id, b.Id}, {b.Id, a.Id}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.Clients.Items.UpdateItem(t.Context(), connect.NewRequest(&v1.UpdateItemRequest{ItemId: pair[0], Upstream: parentUpstream(pair[1])}))
			errors <- err
		}()
	}
	wg.Wait()
	close(errors)
	succeeded, refused := 0, 0
	for err := range errors {
		if err == nil {
			succeeded++
		} else if connect.CodeOf(err) == connect.CodeInvalidArgument {
			refused++
		} else {
			t.Fatal(err)
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("successes=%d refusals=%d", succeeded, refused)
	}
}

func TestBacklogItemUpstream(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "planned")
	parent := newItem(t, f, repo, "Planned parent")
	// Move integration so a mistaken fallback to main cannot pass the test.
	_, other := activeItem(t, f, repo, "Other work")
	path := other.Claim.Path
	git(t, path, "commit", "--allow-empty", "-m", "integration moves")
	integration := git(t, path, "rev-parse", "HEAD")
	git(t, path, "update-ref", "refs/heads/main", integration)
	child := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Planned child", Upstream: parentUpstream(parent.Id)}).Item
	if child.CreatedFromCommit != parent.CreatedFromCommit || child.Upstream.GetItemId() != parent.Id {
		t.Fatalf("child: %v", child)
	}
	explicit := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Explicit child", Upstream: parentUpstream(parent.Id), Base: "main"}).Item
	if explicit.CreatedFromCommit != integration {
		t.Fatalf("explicit base: %v", explicit)
	}
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: child.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: child.Id}).Job)
	shown := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: child.Id, IncludeDescription: true})
	if shown.Item.Upstream.GetItemId() != parent.Id || shown.Ahead != nil || shown.Behind != nil {
		t.Fatalf("pending upstream status: %v", shown)
	}
	review := call(t, f.Clients.Reviews.GetReview, &v1.GetReviewRequest{ItemId: child.Id})
	if review.Revision.BaseCommit != parent.CreatedFromCommit {
		t.Fatalf("planned upstream review: %v", review)
	}
	workspace := call(t, f.Clients.Workspaces.GetWorkspace, &v1.GetWorkspaceRequest{ItemId: child.Id})
	if workspace.Git.Ahead != 0 || workspace.Git.Behind != 0 {
		t.Fatalf("workspace status: %v", workspace)
	}
	failed := call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: child.Id, Local: true}).Job
	eventually(t, "unstarted upstream refusal", func() bool {
		failed = call(t, f.Clients.Jobs.GetJob, &v1.GetJobRequest{JobId: failed.Id}).Job
		return failed.State == v1.JobState_JOB_STATE_FAILED
	})
	if !strings.Contains(failed.Error, "start the upstream item first") || strings.Contains(failed.Error, "rev-parse") {
		t.Fatalf("unstarted upstream: %v", failed)
	}
	if records := call(t, f.Clients.Reviews.ListReviewRevisions, &v1.ListReviewRevisionsRequest{ItemId: child.Id}); len(records.Revisions) != 0 || len(records.Merges) != 0 {
		t.Fatalf("refused merge changed review: %v", records)
	}
	// A one-time target override can still merge without starting the recorded upstream.
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: explicit.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: explicit.Id}).Job)
	apitest.Wait(t, f.Clients, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: explicit.Id, TargetBranch: "main", Local: true}).Job)
	if got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: explicit.Id}).Item; got.Upstream.GetItemId() != parent.Id {
		t.Fatal("explicit target changed upstream")
	}
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: parent.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: parent.Id}).Job)
	shown = call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: child.Id})
	if shown.ComparisonRef != parent.Checkout.Branch || shown.Ahead == nil || shown.Behind == nil || shown.GetAhead() != 0 || shown.GetBehind() != 0 {
		t.Fatalf("started upstream status: %v", shown)
	}
}

func TestItemUpstreams(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "upstreams")
	parent, checkout := activeItem(t, f, repo, "Parent")
	path := checkout.Claim.Path
	initial := git(t, path, "rev-parse", "main")
	if err := os.WriteFile(filepath.Join(path, "parent.txt"), []byte("parent\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, path, "add", "parent.txt")
	git(t, path, "commit", "-m", "parent")
	head := git(t, path, "rev-parse", "HEAD")
	git(t, path, "branch", "develop")
	create := func(title string, u *v1.ItemUpstream, base string) *v1.Item {
		t.Helper()
		return call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: title, Upstream: u, Base: base}).Item
	}
	child := create("Child", parentUpstream(parent.Id), "")
	if child.CreatedFromCommit != head || child.Upstream.GetItemId() != parent.Id {
		t.Fatalf("child: %v", child)
	}
	branchChild := create("Branch child", branchUpstream("develop"), "")
	if branchChild.CreatedFromCommit != head {
		t.Fatalf("branch base: %v", branchChild)
	}
	explicit := create("Explicit base", parentUpstream(parent.Id), "main")
	if explicit.CreatedFromCommit != initial {
		t.Fatalf("explicit base: %v", explicit)
	}
	// Ownership is independent of merge intent.
	child = call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: child.Id, Owner: "item:" + parent.Id}).Item
	if child.Upstream.GetItemId() != parent.Id {
		t.Fatal("ownership changed upstream")
	}
	for _, u := range []*v1.ItemUpstream{branchUpstream("missing-branch"), parentUpstream(child.Id)} {
		refused(t, connect.CodeInvalidArgument, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: child.Id, Upstream: u})
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Missing", Upstream: branchUpstream("missing")})
	missing := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Missing item", Upstream: parentUpstream(missing)})
	other := newItem(t, f, f.Repository(t, "other"), "Other")
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: child.Id, Upstream: parentUpstream(other.Id)})
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: parent.Id, Upstream: parentUpstream(child.Id)})
	// Clearing restores the default and never changes provenance.
	cleared := call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: explicit.Id, Upstream: &v1.ItemUpstream{}}).Item
	if cleared.Upstream != nil || cleared.CreatedFromCommit != initial {
		t.Fatalf("clear: %v", cleared)
	}
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: explicit.Id, Upstream: branchUpstream("develop")})
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: explicit.Id, Upstream: &v1.ItemUpstream{}})

	// The upstream can advance after creation. Counts compare to its branch.
	git(t, path, "commit", "--allow-empty", "-m", "parent moves")
	shown := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: child.Id})
	// Materialize the child's branch before asking for counts.
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: child.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	ensured := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: child.Id})
	apitest.Wait(t, f.Clients, ensured.Job)
	shown = call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: child.Id})
	if shown.ComparisonRef != parent.Checkout.Branch || shown.GetAhead() != 0 || shown.GetBehind() != 1 || shown.Behind == nil {
		t.Fatalf("status: %v", shown)
	}
	childPath := shown.Item.Checkout.Claim.Path
	review := call(t, f.Clients.Reviews.GetReview, &v1.GetReviewRequest{ItemId: child.Id})
	if review.Revision.BaseCommit != head {
		t.Fatalf("review base: %v", review)
	}
	if err := os.WriteFile(filepath.Join(childPath, "child.txt"), []byte("child\n"), 0600); err != nil {
		t.Fatal(err)
	}
	merged := apitest.Wait(t, f.Clients, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: child.Id, Local: true}).Job)
	if merged.GetIntegration().TargetBranch != parent.Checkout.Branch || git(t, path, "rev-parse", "main") != initial {
		t.Fatalf("child merge: %v", merged)
	}
	records := call(t, f.Clients.Reviews.ListReviewRevisions, &v1.ListReviewRevisionsRequest{ItemId: child.Id})
	if len(records.Merges) != 1 || records.Merges[0].TargetRef != "refs/heads/"+parent.Checkout.Branch {
		t.Fatalf("records: %v", records)
	}
	// A branch upstream is also the default merge target.
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: branchChild.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: branchChild.Id}).Job)
	if got := apitest.Wait(t, f.Clients, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: branchChild.Id, Local: true}).Job).GetIntegration().TargetBranch; got != "develop" {
		t.Fatal(got)
	}
	// An explicit target overrides only this merge, not recorded intent.
	apitest.Wait(t, f.Clients, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: child.Id, TargetBranch: "develop", Local: true}).Job)
	if got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: child.Id}).Item.Upstream.GetItemId(); got != parent.Id {
		t.Fatal("override changed upstream")
	}
	apitest.Wait(t, f.Clients, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: parent.Id, Local: true}).Job)
	if git(t, path, "show", "main:child.txt") != "child" {
		t.Fatal("parent did not merge child into main")
	}
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: parent.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED}).Job)
	failed := call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: child.Id, Local: true}).Job
	eventually(t, "closed upstream refusal", func() bool {
		failed = call(t, f.Clients.Jobs.GetJob, &v1.GetJobRequest{JobId: failed.Id}).Job
		return failed.State == v1.JobState_JOB_STATE_FAILED
	})
	if !strings.Contains(failed.Error, "wi edit --upstream") {
		t.Fatalf("closed upstream: %v", failed)
	}
}
