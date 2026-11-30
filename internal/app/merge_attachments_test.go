package app_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/app"
	reviewcore "github.com/regb/workitem/internal/app/core/review"
	"github.com/regb/workitem/internal/itemnotes"
)

func TestMergeLeavesAttachedCopyUntracked(t *testing.T) {
	for _, mode := range []string{"plain", "requested", "keep", "attachment-only"} {
		t.Run(mode, func(t *testing.T) { testMergeAttachedCopy(t, mode) })
	}
}

func testMergeAttachedCopy(t *testing.T, mode string) {
	a, repo, source, item := setupMergeWorkItem(t)
	content := []byte("report\n")
	writeMergeFile(t, source, "REPORT.md", string(content))
	digest, err := itemnotes.WriteBlob(a.Store.ItemDir(item), content)
	if err != nil {
		t.Fatal(err)
	}
	if err := itemnotes.Append(a.Store.ItemDir(item), itemnotes.Note{Time: time.Now(), Text: "Attached report", Attachment: &itemnotes.Attachment{Name: "REPORT.md", Path: "REPORT.md", SHA256: digest, Size: int64(len(content))}}); err != nil {
		t.Fatal(err)
	}
	if mode != "attachment-only" {
		writeMergeFile(t, source, "work.txt", "work\n")
	}
	opts := app.MergeOptions{Selector: item, Local: true, Rebase: mode == "keep"}
	if mode == "requested" {
		request, err := a.MutateReview(context.Background(), app.ReviewMutationOptions{ResolveOptions: app.ResolveOptions{Selector: item}, Mutation: reviewcore.Mutation{OperationID: "request", Kind: "intent", Intent: "request_review", Actor: "requester"}})
		if err != nil {
			t.Fatal(err)
		}
		opts.RevisionID = request.Captured.ID
		m, err := a.Store.LoadManifest(item)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.CaptureCheckpoint(context.Background(), app.CheckpointOptions{ResolveOptions: app.ResolveOptions{Selector: item}, CaptureID: "settled", ClaimID: m.Checkout.Claim.ID, ClaimGeneration: m.Checkout.Claim.Generation, Trigger: "settled"}); err != nil {
			t.Fatal(err)
		}
		shown, err := a.OutstandingMergeRequest(context.Background(), app.ResolveOptions{Selector: item})
		if err != nil || shown.Outdated {
			t.Fatalf("attachment outdated settled request: %+v, %v", shown, err)
		}
		current, err := a.CurrentMergeRequest(context.Background(), app.ResolveOptions{Selector: item})
		if err != nil || current.Outdated {
			t.Fatalf("attachment outdated request: %+v, %v", current, err)
		}
	}
	result, err := a.MergeWorkItem(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "attachment-only" && !result.TargetAdvanced {
		t.Fatal("target not advanced")
	}
	if mode == "attachment-only" && result.SourceCommitted {
		t.Fatal("committed attachment-only checkout")
	}
	if got, err := os.ReadFile(filepath.Join(source, "REPORT.md")); err != nil || string(got) != string(content) {
		t.Fatalf("attached copy: %q, %v", got, err)
	}
	if got := mergeGitOutput(t, source, "status", "--porcelain"); got != "?? REPORT.md" {
		t.Fatalf("status: %s", got)
	}
	if got := mergeGitOutput(t, repo, "ls-tree", "-r", "--name-only", "main"); strings.Contains(got, "REPORT.md") {
		t.Fatalf("attachment merged: %s", got)
	}
	changes, err := a.ItemUncommittedChanges(context.Background(), app.ResolveOptions{Selector: item})
	if err != nil || len(changes.Files) != 0 {
		t.Fatalf("uncommitted: %+v, %v", changes, err)
	}
}
