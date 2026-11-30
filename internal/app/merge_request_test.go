package app_test

import (
	"context"
	"os"
	"testing"

	"github.com/regb/workitem/internal/app"
	reviewcore "github.com/regb/workitem/internal/app/core/review"
)

func TestMergeRequestCapturesNowAndComparesCheckoutContent(t *testing.T) {
	a, _, source, item := setupMergeWorkItem(t)
	ctx := context.Background()
	writeMergeFile(t, source, "work.txt", "requested\n")
	opts := app.ReviewMutationOptions{ResolveOptions: app.ResolveOptions{Selector: item}, Mutation: reviewcore.Mutation{OperationID: "request-now", Kind: "intent", Intent: "request_review", Actor: "item:" + item, Rebase: true}}
	result, err := a.MutateReview(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Captured == nil || result.Captured.ID != "r1" {
		t.Fatal("request without captured revision", result)
	}
	request, err := a.OutstandingMergeRequest(ctx, opts.ResolveOptions)
	if err != nil {
		t.Fatal(err)
	}
	if request == nil || request.Outdated || request.Target.Branch != "main" || request.Message != "Merge Feature" || !request.Rebase {
		t.Fatalf("request: %+v", request)
	}
	retry, err := a.MutateReview(ctx, opts)
	if err != nil || !retry.Reused || len(retry.State.Revisions) != 1 {
		t.Fatal("retry recaptured", retry, err)
	}
	m, _ := a.Store.LoadManifest(item)
	_, err = a.CaptureCheckpoint(ctx, app.CheckpointOptions{ResolveOptions: opts.ResolveOptions, CaptureID: "settlement", ClaimID: m.Checkout.Claim.ID, ClaimGeneration: m.Checkout.Claim.Generation, Trigger: "settled"})
	if err != nil {
		t.Fatal(err)
	}
	request, err = a.OutstandingMergeRequest(ctx, opts.ResolveOptions)
	if err != nil || request == nil || request.Outdated || request.Revision != "r1" {
		t.Fatal("identical newer revision outdated request", request, err)
	}
	// A display lookup succeeds even when the checkout cannot be read.
	if err := os.Rename(source, source+".hidden"); err != nil {
		t.Fatal(err)
	}
	request, lookupErr := a.OutstandingMergeRequest(ctx, opts.ResolveOptions)
	if err := os.Rename(source+".hidden", source); err != nil {
		t.Fatal(err)
	}
	if lookupErr != nil || request == nil || request.Outdated {
		t.Fatal("display accessed checkout", request, lookupErr)
	}
	// Committing the same bytes changes HEAD, not content or consent.
	runMergeGit(t, source, "add", ".")
	runMergeGit(t, source, "commit", "-m", "same bytes")
	request, err = a.OutstandingMergeRequest(ctx, opts.ResolveOptions)
	if err != nil || request.Outdated {
		t.Fatal("commit identity outdated request", request, err)
	}
	writeMergeFile(t, source, "work.txt", "different\n")
	// Display reads only the last capture, even while the checkout changes.
	request, err = a.OutstandingMergeRequest(ctx, opts.ResolveOptions)
	if err != nil || request.Outdated {
		t.Fatal("display inspected uncaptured checkout", request, err)
	}
	request, err = a.CurrentMergeRequest(ctx, opts.ResolveOptions)
	if err != nil || !request.Outdated {
		t.Fatal("dirty checkout not outdated", request, err)
	}
	runMergeGit(t, source, "add", ".")
	runMergeGit(t, source, "commit", "-m", "different bytes")
	_, err = a.CaptureCheckpoint(ctx, app.CheckpointOptions{ResolveOptions: opts.ResolveOptions, CaptureID: "changed-settlement", ClaimID: m.Checkout.Claim.ID, ClaimGeneration: m.Checkout.Claim.Generation, Trigger: "settled"})
	if err != nil {
		t.Fatal(err)
	}
	request, err = a.OutstandingMergeRequest(ctx, opts.ResolveOptions)
	if err != nil || !request.Outdated {
		t.Fatal("committed checkout not outdated", request, err)
	}
	writeMergeFile(t, source, "work.txt", "requested\n")
	request, err = a.CurrentMergeRequest(ctx, opts.ResolveOptions)
	if err != nil || request.Outdated {
		t.Fatal("restored content still outdated", request, err)
	}
}

func TestMergeRequestWithdrawAndCaptureFence(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	ctx := context.Background()
	writeMergeFile(t, source, "shared.txt", "shared ancestor\n")
	runMergeGit(t, source, "add", ".")
	runMergeGit(t, source, "commit", "-m", "shared ancestor")
	targetBase := mergeGitOutput(t, source, "rev-parse", "HEAD")
	runMergeGit(t, repo, "branch", "other-target", targetBase)
	writeMergeFile(t, source, "work.txt", "request\n")
	opts := app.ReviewMutationOptions{ResolveOptions: app.ResolveOptions{Selector: item}, Mutation: reviewcore.Mutation{OperationID: "request", Kind: "intent", Intent: "request_review", Actor: "requester", Target: reviewcore.Target{Branch: "refs/heads/other-target"}, Message: "Proposed squash"}}
	result, err := a.MutateReview(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Captured.Base != targetBase {
		t.Fatalf("request base %s differs from explicit target ancestor %s", result.Captured.Base, targetBase)
	}
	request := result.State.OutstandingRequest()
	if request == nil || request.Target.Branch != "other-target" || request.Message != "Proposed squash" {
		t.Fatalf("unresolved request: %+v", request)
	}
	withdraw := app.ReviewMutationOptions{ResolveOptions: opts.ResolveOptions, Mutation: reviewcore.Mutation{OperationID: "bad-withdraw", Kind: "intent", Intent: "withdraw_request", Actor: "other"}}
	if _, err := a.MutateReview(ctx, withdraw); err == nil {
		t.Fatal("nonrequester withdrew")
	}
	withdraw.Mutation.Actor = "requester"
	withdraw.Mutation.OperationID = "withdraw"
	if _, err := a.MutateReview(ctx, withdraw); err != nil {
		t.Fatal(err)
	}
	if request, err := a.OutstandingMergeRequest(ctx, opts.ResolveOptions); err != nil || request != nil {
		t.Fatal("withdrawal left request", request, err)
	}
	opts.Mutation.OperationID = "stale-claim"
	opts.ClaimID = "stale"
	opts.ClaimGeneration = 99
	if _, err := a.MutateReview(ctx, opts); err == nil {
		t.Fatal("stale claim requested")
	}
	state, err := a.ReviewRecords.LoadReview(ctx, item)
	if err != nil || len(state.Revisions) != 1 || state.OutstandingRequest() != nil {
		t.Fatal("failed capture left request or revision", state, err)
	}
}
