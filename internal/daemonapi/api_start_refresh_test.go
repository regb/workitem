package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

func refreshJob(t *testing.T, f *apitest.Fixture, item string) *v1.Job {
	t.Helper()
	started := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{Refresh: true, SendNothing: true, Mode: v1.AgentMode_AGENT_MODE_HEADLESS}})
	var job *v1.Job
	eventually(t, "refresh job to finish", func() bool {
		job = call(t, f.Clients.Jobs.GetJob, &v1.GetJobRequest{JobId: started.Job.Id}).Job
		return job.State == v1.JobState_JOB_STATE_FAILED || job.State == v1.JobState_JOB_STATE_SUCCEEDED
	})
	return job
}

func TestStartRefresh(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "refresh")
	parent, workspace := activeItem(t, f, repo, "upstream")
	child := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "refresh me", Upstream: parentUpstream(parent.Id)}).Item
	old := child.CreatedFromCommit
	path := workspace.Claim.Path
	if err := os.WriteFile(filepath.Join(path, "new-base"), []byte("new base"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, path, "add", ".")
	git(t, path, "commit", "-m", "upstream advances")
	head := git(t, path, "rev-parse", "HEAD")
	job := refreshJob(t, f, child.Id)
	if job.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal(job)
	}
	shown := lifecycleItem(t, f, child.Id).Item
	if shown.CreatedFromCommit != old || git(t, shown.Checkout.Claim.Path, "rev-parse", "HEAD") != head {
		t.Fatalf("refreshed item: %v", shown)
	}
	history := apitest.WaitHistory(t, f.Clients, child.Id, 2)
	first := messageText(history[0])
	for _, expected := range []string{old, head, "1 commits newer", "description may describe older code"} {
		if !strings.Contains(first, expected) {
			t.Fatalf("missing %q: %s", expected, first)
		}
	}
	lifecycleSettled(t, f, child.Id)
	events := call(t, f.Clients.Items.ListItemEvents, &v1.ListItemEventsRequest{ItemId: child.Id})
	if !strings.Contains(events.String(), "started_from_commit") || !strings.Contains(events.String(), head) {
		t.Fatalf("events: %v", events)
	}
	// Capturing r1 after refresh must not include the upstream's new file.
	revision := call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: child.Id, CaptureId: "refresh-first", ExpectedClaimId: shown.Checkout.Claim.Id, ExpectedClaimGeneration: shown.Checkout.Claim.Generation}).Revision
	if revision.BaseCommit != head {
		t.Fatalf("first revision: %v", revision)
	}
	childPath := shown.Checkout.Claim.Path
	if err := os.WriteFile(filepath.Join(childPath, "own"), []byte("own work"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, childPath, "add", ".")
	git(t, childPath, "commit", "-m", "own work")
	later := call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: child.Id, CaptureId: "refresh-later", ExpectedClaimId: shown.Checkout.Claim.Id, ExpectedClaimGeneration: shown.Checkout.Claim.Generation}).Revision
	if later.BaseCommit != head || later.Id == revision.Id {
		t.Fatalf("later revision: %v", later)
	}
}

func TestStartRefreshUnavailableRemote(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "unavailable")
	item := newItem(t, f, repo, "refresh offline")
	call(t, f.Clients.Repositories.SetUpstream, &v1.SetUpstreamRequest{RepositoryId: repo, Url: filepath.Join(f.Root, "missing-remote"), Branch: "main"})
	job := refreshJob(t, f, item.Id)
	if !strings.Contains(strings.Join(job.Warnings, " "), "using local integration branch") {
		t.Fatalf("missing synchronization warning: %v", job)
	}
	shown := lifecycleItem(t, f, item.Id).Item
	if shown.Checkout.Claim == nil || git(t, shown.Checkout.Claim.Path, "rev-parse", "HEAD") != item.CreatedFromCommit {
		t.Fatalf("local fallback: %v", shown)
	}
}

func TestStartRefreshGuards(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "guards")
	parent, parentWS := activeItem(t, f, repo, "upstream")
	newChild := func(title string) *v1.Item {
		return call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: title, Upstream: parentUpstream(parent.Id)}).Item
	}
	absent := newChild("absent")
	existing := newChild("existing")
	own := newChild("own")
	dirty := newChild("dirty")
	for _, item := range []*v1.Item{existing, own, dirty} {
		call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
		apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id}).Job)
	}
	ownPath := lifecycleItem(t, f, own.Id).Item.Checkout.Claim.Path
	git(t, ownPath, "commit", "--allow-empty", "-m", "own1")
	git(t, ownPath, "commit", "--allow-empty", "-m", "own2")
	dirtyPath := lifecycleItem(t, f, dirty.Id).Item.Checkout.Claim.Path
	if err := os.WriteFile(filepath.Join(dirtyPath, "dirty"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, parentWS.Claim.Path, "commit", "--allow-empty", "-m", "advance")
	head := git(t, parentWS.Claim.Path, "rev-parse", "HEAD")
	// No refresh retains the original base, even when the upstream moved.
	unchanged := newItem(t, f, repo, "unchanged")
	git(t, parentWS.Claim.Path, "update-ref", "refs/heads/main", head)
	started := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: unchanged.Id, Start: &v1.StartOptions{SendNothing: true, Mode: v1.AgentMode_AGENT_MODE_HEADLESS}})
	eventually(t, "ordinary start to finish", func() bool {
		return call(t, f.Clients.Jobs.GetJob, &v1.GetJobRequest{JobId: started.Job.Id}).Job.State == v1.JobState_JOB_STATE_FAILED
	})
	unchangedPath := lifecycleItem(t, f, unchanged.Id).Item.Checkout.Claim.Path
	if got := git(t, unchangedPath, "rev-parse", "HEAD"); got != unchanged.CreatedFromCommit {
		t.Fatalf("ordinary start refreshed: %s", got)
	}
	for _, item := range []*v1.Item{absent, existing} {
		job := refreshJob(t, f, item.Id) // Agent startup fails, but the refreshed branch is durable.
		if !strings.Contains(job.Error, "agent") && job.State != v1.JobState_JOB_STATE_FAILED {
			t.Fatalf("job: %v", job)
		}
		path := lifecycleItem(t, f, item.Id).Item.Checkout.Claim.Path
		if got := git(t, path, "rev-parse", "HEAD"); got != head {
			t.Fatalf("refresh %s: %s != %s; job %v", item.Title, got, head, job)
		}
	}
	if job := refreshJob(t, f, own.Id); !strings.Contains(job.Error, "2 commits of its own; rebase instead") {
		t.Fatal(job)
	}
	if job := refreshJob(t, f, dirty.Id); job.State != v1.JobState_JOB_STATE_FAILED {
		t.Fatal(job)
	}
	if data, err := os.ReadFile(filepath.Join(dirtyPath, "dirty")); err != nil || string(data) != "keep" {
		t.Fatalf("dirty work lost: %s %v", data, err)
	}
	divergent := newChild("divergent")
	git(t, parentWS.Claim.Path, "checkout", "--orphan", "unrelated")
	git(t, parentWS.Claim.Path, "commit", "--allow-empty", "-m", "unrelated root")
	unrelated := git(t, parentWS.Claim.Path, "rev-parse", "HEAD")
	git(t, parentWS.Claim.Path, "update-ref", "refs/heads/"+parent.Checkout.Branch, unrelated)
	if job := refreshJob(t, f, divergent.Id); !strings.Contains(job.Error, "not on the upstream's history") || !strings.Contains(job.Error, "wi edit --upstream") {
		t.Fatal(job)
	}
}
