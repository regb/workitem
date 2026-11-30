package model

import (
	"fmt"
	"strings"

	"github.com/regb/workitem/internal/apperr"
)

// ItemUpstream names a branch directly or through another item. Exactly one
// field is set. A nil upstream means the repository's integration branch.
type ItemUpstream struct {
	Branch string `json:"branch,omitempty"`
	ItemID string `json:"item_id,omitempty"`
}

func (u *ItemUpstream) Empty() bool { return u == nil || u.Branch == "" && u.ItemID == "" }

// UpstreamBranch validates item references and cycles against one consistent
// set of manifests. Branch existence is checked by the Git adapter.
func UpstreamBranch(m Manifest, items []Manifest) (string, error) {
	if m.Upstream.Empty() {
		return m.Repository.IntegrationBranch, nil
	}
	u := m.Upstream
	if u.Branch != "" {
		if u.ItemID != "" || strings.TrimSpace(u.Branch) != u.Branch {
			return "", apperr.Invalidf("upstream must name exactly one branch or item")
		}
		return u.Branch, nil
	}
	byID := make(map[string]Manifest, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	seen := map[string]bool{m.ID: true}
	current := u.ItemID
	branch := ""
	for current != "" {
		if seen[current] {
			return "", apperr.Invalidf("upstream item chain contains a cycle")
		}
		seen[current] = true
		item, ok := byID[current]
		if !ok {
			return "", apperr.Invalidf("upstream item %s does not exist", current)
		}
		if RepositoryKey(item.Repository) != RepositoryKey(m.Repository) {
			return "", apperr.Invalidf("upstream item must belong to the same repository")
		}
		if branch == "" {
			branch = item.Checkout.Specification.Branch
		}
		current = ""
		if item.Upstream != nil {
			current = item.Upstream.ItemID
		}
	}
	if branch == "" {
		return "", fmt.Errorf("upstream item has no branch")
	}
	return branch, nil
}
