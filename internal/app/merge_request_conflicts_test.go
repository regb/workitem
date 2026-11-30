package app_test

import (
	"context"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/app"
	reviewcore "github.com/regb/workitem/internal/app/core/review"
)

func TestRequestedMergeBecomesConflictingWhenTargetMoves(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	ctx := context.Background()
	writeMergeFile(t, source, "README.md", "requested content\n")
	m, err := a.ResolveItem(ctx, app.ResolveOptions{Selector: item})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.MutateReview(ctx, app.ReviewMutationOptions{ResolveOptions: app.ResolveOptions{Selector: item}, ClaimID: m.Checkout.Claim.ID, ClaimGeneration: m.Checkout.Claim.Generation, Mutation: reviewcore.Mutation{OperationID: "request", Kind: "intent", Intent: "request_review", Actor: "item:" + item}})
	if err != nil {
		t.Fatal(err)
	}
	if conflict, err := a.RefreshMergeRequestConflict(ctx, app.ResolveOptions{Selector: item}); err != nil || conflict != nil {
		t.Fatalf("initial request: %+v, %v", conflict, err)
	}
	beforeSource := mergeGitOutput(t, source, "rev-parse", "HEAD")
	writeMergeFile(t, repo, "README.md", "target content\n")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "target moved into conflict")
	target := mergeGitOutput(t, repo, "rev-parse", "main")
	conflict, err := a.RefreshMergeRequestConflict(ctx, app.ResolveOptions{Selector: item})
	if err != nil || conflict == nil {
		t.Fatalf("expected conflict: %+v, %v", conflict, err)
	}
	if strings.Join(conflict.Files, ",") != "README.md" || !strings.Contains(strings.Join(conflict.Commits, "\n"), "target moved into conflict") {
		t.Fatalf("missing evidence: %+v", conflict)
	}
	if mergeGitOutput(t, source, "rev-parse", "HEAD") != beforeSource || mergeGitOutput(t, repo, "rev-parse", "main") != target || mergeGitOutput(t, source, "show", ":README.md") == "requested content" {
		t.Fatal("trial moved source, target or source index")
	}
	state, err := a.ReviewRecordsFor(ctx, app.ResolveOptions{Selector: item})
	if err != nil || !state.OutstandingRequest().Conflicting {
		t.Fatalf("conflict not recorded: %+v %v", state, err)
	}
	if again, err := a.RefreshMergeRequestConflict(ctx, app.ResolveOptions{Selector: item}); err != nil || again != nil {
		t.Fatalf("repeated conflict notice: %+v, %v", again, err)
	}
	runMergeGit(t, repo, "reset", "--hard", "HEAD^")
	if cleared, err := a.RefreshMergeRequestConflict(ctx, app.ResolveOptions{Selector: item}); err != nil || cleared != nil {
		t.Fatalf("clearing conflict: %+v, %v", cleared, err)
	}
	state, _ = a.ReviewRecordsFor(ctx, app.ResolveOptions{Selector: item})
	if state.OutstandingRequest().Conflicting {
		t.Fatal("clean target retained conflict flag")
	}
}

func TestMergeConflictRefreshIgnoresItemWithoutRequest(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "README.md", "source conflict\n")
	writeMergeFile(t, repo, "README.md", "target conflict\n")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "target")
	if conflict, err := a.RefreshMergeRequestConflict(context.Background(), app.ResolveOptions{Selector: item}); err != nil || conflict != nil {
		t.Fatalf("unrequested work checked: %+v, %v", conflict, err)
	}
}
