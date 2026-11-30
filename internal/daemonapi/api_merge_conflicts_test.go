package daemonapi_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

func TestUpstreamMoveConflictsOnlyOutstandingRequests(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "conflicts")
	target, targetCheckout := activeItem(t, f, repo, "target")
	source, sourceCheckout := activeItem(t, f, repo, "requested")
	unrequested, _ := activeItem(t, f, repo, "no request")
	for _, item := range []*v1.Item{source, unrequested} {
		call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: item.Id, Upstream: &v1.ItemUpstream{Target: &v1.ItemUpstream_ItemId{ItemId: target.Id}}})
	}
	if err := os.WriteFile(filepath.Join(sourceCheckout.Claim.Path, "conflict.txt"), []byte("requested\n"), 0600); err != nil {
		t.Fatal(err)
	}
	call(t, f.Clients.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: source.Id, OperationId: "request", Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW, ExpectedClaimId: sourceCheckout.Claim.Id, ExpectedClaimGeneration: sourceCheckout.Claim.Generation})
	beforeSource := git(t, sourceCheckout.Claim.Path, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(targetCheckout.Claim.Path, "conflict.txt"), []byte("target\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, targetCheckout.Claim.Path, "add", ".")
	git(t, targetCheckout.Claim.Path, "commit", "-m", "oldest target move")
	for i := 1; i <= 12; i++ {
		git(t, targetCheckout.Claim.Path, "commit", "--allow-empty", "-m", fmt.Sprintf("target moved %02d", i))
	}
	targetSHA := git(t, targetCheckout.Claim.Path, "rev-parse", "HEAD")
	// External Git moves are not polled, nor does showing an item trial-merge.
	time.Sleep(5500 * time.Millisecond)
	if got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: source.Id}).Item.MergeRequest; got == nil || got.Conflicting {
		t.Fatalf("external move was polled: %v", got)
	}
	job := reposFinished(t, f, call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: source.Id, Local: true}).Job)
	if job.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(job.Error, "conflict") {
		t.Fatal(job)
	}
	eventually(t, "conflict observation", func() bool {
		got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: source.Id}).Item
		return got.MergeRequest != nil && got.MergeRequest.Conflicting
	})
	eventually(t, "conflict notice", func() bool {
		history := call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: source.Id})
		for _, message := range history.Messages {
			text := messageText(message)
			if strings.Contains(text, "Rebase onto") && strings.Contains(text, "conflict.txt") && strings.Contains(text, "target moved 12") && strings.Contains(text, "3 more target commits") && !strings.Contains(text, "oldest target move") {
				return true
			}
		}
		return false
	})
	if git(t, sourceCheckout.Claim.Path, "rev-parse", "HEAD") != beforeSource || git(t, targetCheckout.Claim.Path, "rev-parse", "HEAD") != targetSHA {
		t.Fatal("trial moved a branch")
	}
	history := call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: unrequested.Id})
	if len(history.Messages) != 0 {
		t.Fatal("unrequested item received a notice")
	}
}
