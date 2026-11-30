package app

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/store"
)

type upstreamLookupStore struct {
	Store
	items   map[string]model.Manifest
	loaded  []string
	loadErr error
}

func (s *upstreamLookupStore) LoadManifest(id string) (model.Manifest, error) {
	s.loaded = append(s.loaded, id)
	if s.loadErr != nil {
		return model.Manifest{}, s.loadErr
	}
	item, ok := s.items[id]
	if !ok {
		return model.Manifest{}, store.ErrNotFound
	}
	return item, nil
}
func (*upstreamLookupStore) ListManifests() ([]model.Manifest, []error) {
	panic("upstream resolution must not list manifests")
}

func TestItemUpstreamStatusLoadsOnlyTheChain(t *testing.T) {
	repo := model.Repository{ID: "repo", Name: "demo", IntegrationBranch: "main", CurrentRoot: "/store.git"}
	child := model.Manifest{ID: "child", Repository: repo, Upstream: &model.ItemUpstream{ItemID: "parent"}, Checkout: model.NewCheckout("", "", "child-branch")}
	parent := model.Manifest{ID: "parent", Repository: repo, Upstream: &model.ItemUpstream{ItemID: "grandparent"}, Checkout: model.NewCheckout("", "", "parent-branch")}
	grandparent := model.Manifest{ID: "grandparent", Repository: repo, Checkout: model.NewCheckout("", "", "grandparent-branch")}
	st := &upstreamLookupStore{items: map[string]model.Manifest{parent.ID: parent, grandparent.ID: grandparent}}
	git := &trackingGit{}
	a := &App{Store: st, Git: git}
	shown := a.showRepository(context.Background(), child)
	if shown.Base != "parent-branch" || !reflect.DeepEqual(st.loaded, []string{"parent", "grandparent"}) {
		t.Fatalf("status=%+v loaded=%v", shown, st.loaded)
	}
	// Merging reuses the direct upstream loaded during the walk.
	parent.State = model.StateClosed
	st.items[parent.ID] = parent
	st.loaded = nil
	if _, err := a.ItemUpstreamBranch(context.Background(), child, true); err == nil || !strings.Contains(err.Error(), "wi edit --upstream") {
		t.Fatalf("closed upstream: %v", err)
	}
	if !reflect.DeepEqual(st.loaded, []string{"parent", "grandparent"}) {
		t.Fatal(st.loaded)
	}
}

func TestItemUpstreamLookupErrors(t *testing.T) {
	m := model.Manifest{ID: "child", Repository: model.Repository{ID: "repo"}, Upstream: &model.ItemUpstream{ItemID: "missing"}}
	st := &upstreamLookupStore{}
	a := &App{Store: st}
	if _, err := a.ItemUpstreamBranch(context.Background(), m, false); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing upstream: %v", err)
	}
	st.loadErr = apperr.NotFoundf("missing coordinator manifest")
	if _, err := a.ItemUpstreamBranch(context.Background(), m, false); !errors.Is(err, apperr.Invalid) {
		t.Fatalf("missing coordinator upstream: %v", err)
	}
	st.loadErr = errors.New("manifest read failed")
	if _, err := a.ItemUpstreamBranch(context.Background(), m, false); !errors.Is(err, st.loadErr) {
		t.Fatalf("read failure: %v", err)
	}
}
