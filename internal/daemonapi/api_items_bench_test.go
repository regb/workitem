package daemonapi_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/itemnotes"
	"github.com/regb/workitem/internal/model"
)

// Sizes of the benchmarks' installation: mostly closed items, as one used
// for a few months has.
const (
	benchItems   = 3000
	benchActive  = 100
	benchBacklog = 100
	benchRepos   = 10
)

// benchFixture is a daemon with benchItems items, each with a description and
// notes, and an observation for the open ones.
func benchFixture(b *testing.B) (*apitest.Fixture, []string) {
	b.Helper()
	f := apitest.New(b)
	repos := make([]string, benchRepos)
	for i := range repos {
		repos[i] = f.Repository(b, fmt.Sprintf("repo-%d", i))
	}
	paragraph := strings.Repeat("The quick brown fox jumps over the lazy dog, then rests. ", 35)
	now := time.Now().UTC()
	ids := make([]string, benchItems)
	manifests := map[string]coordinator.ImportedManifest{}
	updates := []coordinator.ProjectionUpdate{}
	for i := range ids {
		id, err := model.NewID()
		if err != nil {
			b.Fatal(err)
		}
		ids[i] = id
		m := model.NewManifest(id, fmt.Sprintf("bench-%d", i), fmt.Sprintf("Benchmark item %d", i), []string{"bench", fmt.Sprintf("group-%d", i%7)}, false, now.Add(-time.Duration(i)*time.Minute), model.Repository{ID: repos[i%benchRepos], CreatedFromCommit: strings.Repeat("a", 40)}, model.Checkout{})
		m.AgentSettings = map[string]string{"model": "some-model"}
		switch {
		case i < benchActive:
			m.State = model.StateActive
			if i%5 == 4 {
				m.Owner = model.ItemPrincipal(ids[i-1])
			}
		case i >= benchActive+benchBacklog:
			m.State, m.Resolution, m.ClosedSlug, m.Slug = model.StateClosed, "completed", m.Slug, ""
		}
		manifests[id] = coordinator.ImportedManifest{Manifest: m, Digest: id}
		if m.State != model.StateClosed {
			raw, err := json.Marshal(coordinator.AgentObservation{WorkItemID: id, Status: "idle", ObservedAt: now})
			if err != nil {
				b.Fatal(err)
			}
			updates = append(updates, coordinator.ProjectionUpdate{Projection: coordinator.AgentObservationProjection, Key: id, Value: raw})
		}
		dir := f.App().Store.ItemDir(id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, model.DescriptionFilename), []byte(fmt.Sprintf("Needle%d of the haystack.\n\n%s", i%100, paragraph)), 0o600); err != nil {
			b.Fatal(err)
		}
		// Written at once: an appended note is flushed to disk on its own.
		var notes []byte
		for n := range 4 {
			line, err := json.Marshal(itemnotes.Note{Time: now, Text: fmt.Sprintf("Progress %d: ran the checks, all pass.", n)})
			if err != nil {
				b.Fatal(err)
			}
			notes = append(append(notes, line...), '\n')
		}
		if err := os.WriteFile(filepath.Join(dir, itemnotes.NotesFilename), notes, 0o600); err != nil {
			b.Fatal(err)
		}
		for _, name := range []string{model.DescriptionFilename, itemnotes.NotesFilename} {
			if err := os.Chtimes(filepath.Join(dir, name), m.CreatedAt, m.CreatedAt.Add(-time.Hour)); err != nil {
				b.Fatal(err)
			}
		}
	}
	if _, err := f.Core().Database().SyncImportedManifests(manifests, true); err != nil {
		b.Fatal(err)
	}
	if err := f.Core().Database().UpdateProjections(updates); err != nil {
		b.Fatal(err)
	}
	return f, ids
}

// BenchmarkItems measures the item reads through the daemon's socket:
//
//	go test ./internal/daemonapi -run '^$' -bench BenchmarkItems
func BenchmarkItems(b *testing.B) {
	f, ids := benchFixture(b)
	search := func(req *v1.SearchItemsRequest, total uint32) func(*testing.B) {
		return func(b *testing.B) {
			for b.Loop() {
				found, err := f.Clients.Items.SearchItems(b.Context(), connect.NewRequest(req))
				if err != nil {
					b.Fatal(err)
				}
				if found.Msg.Total != total {
					b.Fatalf("found %d items, want %d", found.Msg.Total, total)
				}
			}
		}
	}
	active := []v1.ItemState{v1.ItemState_ITEM_STATE_ACTIVE}
	b.Run("SearchAll", search(&v1.SearchItemsRequest{Query: "needle42"}, benchItems/100))
	b.Run("SearchActive", search(&v1.SearchItemsRequest{Query: "needle42", States: active}, benchActive/100))
	b.Run("SearchNothing", search(&v1.SearchItemsRequest{Query: "absent"}, 0))
	list := func(req *v1.ListItemsRequest) func(*testing.B) {
		return func(b *testing.B) {
			for b.Loop() {
				listed, err := f.Clients.Items.ListItems(b.Context(), connect.NewRequest(req))
				if err != nil {
					b.Fatal(err)
				}
				if len(listed.Msg.Items) == 0 {
					b.Fatal("listed nothing")
				}
			}
		}
	}
	b.Run("ListActive", list(&v1.ListItemsRequest{States: active}))
	b.Run("ListAttention", list(&v1.ListItemsRequest{Order: v1.ListOrder_LIST_ORDER_ATTENTION}))
	b.Run("Show", func(b *testing.B) {
		for b.Loop() {
			if _, err := f.Clients.Items.GetItem(b.Context(), connect.NewRequest(&v1.GetItemRequest{ItemId: ids[1], IncludeDescription: true})); err != nil {
				b.Fatal(err)
			}
		}
	})
}
