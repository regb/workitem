package cli

import (
	"context"
	"fmt"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// reviewStandingLine says where review of an item stands, naming reviewers
// by slug when they are items: "approved by review-auth on r4".
func reviewStandingLine(ctx context.Context, cfg Config, review *v1.ReviewStanding) string {
	var parts []string
	if len(review.ApprovedBy) > 0 {
		parts = append(parts, "approved by "+reviewerNames(ctx, cfg, review.ApprovedBy))
	}
	if len(review.ChangesRequestedBy) > 0 {
		parts = append(parts, "changes requested by "+reviewerNames(ctx, cfg, review.ChangesRequestedBy))
	}
	line := strings.Join(parts, "; ") + " on " + review.RevisionId
	if review.CarriedFrom != "" {
		line += fmt.Sprintf(" (carried from %s across a rebase)", review.CarriedFrom)
	}
	if !review.Current {
		line += "; the item changed since"
	}
	return line
}

// reviewMarker is a list row's short review state.
func reviewMarker(review *v1.ReviewStanding) string {
	switch {
	case review == nil:
		return ""
	case !review.Current:
		return "review outdated"
	case len(review.ChangesRequestedBy) > 0:
		return "changes requested"
	case len(review.ApprovedBy) > 0:
		return "approved"
	}
	return ""
}

func reviewerNames(ctx context.Context, cfg Config, principals []string) string {
	names := make([]string, 0, len(principals))
	for _, principal := range principals {
		names = append(names, reviewerName(ctx, cfg, principal))
	}
	return strings.Join(names, ", ")
}

// reviewerName shows an item principal by its slug, or a closed item by its
// quoted title, falling back to the principal; a user principal shows its
// name.
func reviewerName(ctx context.Context, cfg Config, principal string) string {
	if user, ok := strings.CutPrefix(principal, "user:"); ok {
		return user
	}
	id, ok := strings.CutPrefix(principal, "item:")
	if !ok || cfg.API == nil || cfg.API.Items == nil {
		return principal
	}
	item, err := cfg.API.Items.GetItem(ctx, rpcRequest(cfg, &v1.GetItemRequest{ItemId: id}))
	if err != nil {
		return principal
	}
	// A closed item has no slug; its title still names it.
	if slug := item.Msg.Item.GetSlug(); slug != "" {
		return slug
	}
	if title := item.Msg.Item.GetTitle(); title != "" {
		return fmt.Sprintf("%q", title)
	}
	return principal
}

// renderReviewIntent lists a revision's verdicts and merge requests, oldest
// first, each with who recorded it.
func renderReviewIntent(ctx context.Context, cfg Config, revision string, intent *v1.GetReviewIntentResponse) {
	state := "not approved"
	if intent.Approved {
		state = "approved"
	}
	fmt.Fprintf(cfg.Stdout, "%s: %s\n", revision, state)
	names := map[string]string{}
	for _, a := range intent.Approvals {
		if _, ok := names[a.Actor]; !ok {
			names[a.Actor] = reviewerName(ctx, cfg, a.Actor)
		}
		kind := strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(a.Kind.String(), "APPROVAL_KIND_")), "_", " ")
		line := fmt.Sprintf("  %s  %-17s  %s", humanTime(a.CreatedAt), kind, names[a.Actor])
		if a.CarriedFromRevisionId != "" {
			line += " (given on " + a.CarriedFromRevisionId + ", carried across a rebase)"
		}
		if a.Message != "" {
			line += ": " + a.Message
		}
		fmt.Fprintln(cfg.Stdout, line)
	}
}
