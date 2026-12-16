package cli

import (
	"context"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func TestReviewStandingWording(t *testing.T) {
	ctx := context.Background()
	review := &v1.ReviewStanding{RevisionId: "r4", Current: true, ApprovedBy: []string{"user:ana", "item:X"}, CarriedFrom: "r3"}
	if got := reviewStandingLine(ctx, Config{}, review); got != "approved by ana, item:X on r4 (carried from r3 across a rebase)" {
		t.Fatalf("line: %q", got)
	}
	if got := reviewMarker(review); got != "approved" {
		t.Fatalf("marker: %q", got)
	}
	review.ChangesRequestedBy = []string{"user:bo"}
	if got := reviewMarker(review); got != "changes requested" {
		t.Fatalf("marker: %q", got)
	}
	review.Current = false
	if got := reviewMarker(review); got != "review outdated" {
		t.Fatalf("marker: %q", got)
	}
	if got := reviewStandingLine(ctx, Config{}, &v1.ReviewStanding{RevisionId: "r2", ChangesRequestedBy: []string{"user:bo"}}); got != "changes requested by bo on r2; the item changed since" {
		t.Fatalf("line: %q", got)
	}
}
