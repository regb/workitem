package app_test

import (
	"context"
	"testing"

	"github.com/regb/workitem/internal/app"
)

func TestMergeWithoutApprovalRequirementAllowsRequestedChanges(t *testing.T) {
	a, _, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "feature", "reviewed\n")
	revision := captureMergeRevision(t, a, item)
	setMergeVerdict(t, a, context.Background(), item, revision.ID, "request_changes")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, RevisionID: revision.ID})
	if err != nil || !result.Recorded {
		t.Fatal(result, err)
	}
}
