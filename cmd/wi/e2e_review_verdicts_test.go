package main

import (
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func TestCLIReviewVerdicts(t *testing.T) {
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "test", "--from", f.source, "--local")
	var created v1.CreateItemResponse
	f.json(&created, "new", "--repo", added.Repository.Id, "--title", "Review verdict")
	id := created.Item.Id
	f.run("state", "set", "active", "--item", id)
	f.run("workspace", "ensure", id)
	var captured v1.CaptureReviewRevisionResponse
	f.json(&captured, "review", "checkpoint", "--item", id, "--capture-id", "review")
	revision := captured.Revision.Id
	var draft v1.SaveReviewDraftResponse
	f.json(&draft, "review", "comment", "--item", id, "--revision", revision, "-m", "Detailed concern")
	if out, err := f.command("review", "publish", "--item", id, "--revision", revision, "--drafts", draft.Result.DraftId); err == nil || !strings.Contains(string(out), "verdict is required") {
		t.Fatalf("missing verdict: %v %s", err, out)
	}
	var round v1.PublishReviewRoundResponse
	f.json(&round, "review", "publish", "--item", id, "--revision", revision, "--drafts", draft.Result.DraftId, "--verdict", "request-changes", "--summary", "Handle the edge case")
	var intent v1.GetReviewIntentResponse
	f.json(&intent, "review", "verdict", revision, "--item", id)
	if len(intent.Approvals) != 1 || intent.Approvals[0].Id != round.Result.ApprovalId || intent.Approvals[0].Kind != v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES || intent.Approvals[0].Message != "Handle the edge case" {
		t.Fatal(intent.String())
	}
	f.run("review", "resolve", "t1", "--item", id, "--revision", revision, "--verdict", "approve", "--summary", "Fix verified")
	f.json(&intent, "review", "verdict", revision, "--item", id)
	if !intent.Approved || len(intent.Approvals) != 2 {
		t.Fatal(intent.String())
	}
	f.run("review", "withdraw-approval", revision, "--item", id, "-m", "Needs another look")
	f.json(&intent, "review", "verdict", revision, "--item", id)
	if intent.Approved {
		t.Fatal("approval withdrawal not recorded")
	}
}
