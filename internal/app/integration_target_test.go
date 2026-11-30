package app

import (
	"context"
	"errors"
	"testing"

	"github.com/regb/workitem/internal/model"
)

type mergeTargetStore struct {
	Store
	items []model.Manifest
	errs  []error
}

func (s *mergeTargetStore) ListManifests() ([]model.Manifest, []error) { return s.items, s.errs }

func TestResolveMergeTarget(t *testing.T) {
	repo := model.Repository{ID: "repo", IntegrationBranch: "main"}
	source := model.Manifest{ID: "source", Repository: repo}
	target := model.Manifest{ID: "target", Repository: repo, Checkout: model.NewCheckout("", "", "item-branch")}
	otherRepo := model.Manifest{ID: "other-repo", Repository: model.Repository{ID: "elsewhere"}, Checkout: model.NewCheckout("", "", "main")}
	st := &mergeTargetStore{items: []model.Manifest{target, otherRepo}}
	a := &App{Store: st}
	for _, tc := range []struct{ name, explicit, branch, item string }{
		{"integration default", "", "main", ""},
		{"explicit branch", "develop", "develop", ""},
		{"item without checkout", "item-branch", "item-branch", "target"},
		{"full branch ref", "refs/heads/item-branch", "item-branch", "target"},
		{"normalize only once", "refs/heads/refs/heads/nested", "refs/heads/nested", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := a.ResolveMergeTarget(context.Background(), source, tc.explicit)
			if err != nil || got != (MergeTarget{Branch: tc.branch, ItemID: tc.item, RepositoryID: repo.ID}) {
				t.Fatalf("target=%+v err=%v", got, err)
			}
		})
	}
	st.errs = []error{errors.New("cannot enumerate item branches")}
	if _, err := a.ResolveMergeTarget(context.Background(), source, "item-branch"); !errors.Is(err, st.errs[0]) {
		t.Fatalf("lookup failure must refuse resolution: %v", err)
	}
}
