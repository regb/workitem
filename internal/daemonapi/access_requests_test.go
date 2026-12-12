package daemonapi

import (
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/testutil"
)

// Access requests are coordinator records: a daemon restart keeps them, and
// a malformed record is dropped without failing the others.
func TestAccessRequestsSurviveARestart(t *testing.T) {
	root := testutil.ShortTempDir(t)
	asker, _ := model.NewID()
	wanted, _ := model.NewID()
	open := func() *Server {
		t.Helper()
		core, err := coordinator.NewServer(filepath.Join(root, "data"), filepath.Join(root, "socket"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { core.Close() })
		return &Server{Core: core, Local: core.LocalClient(), callbacksClosed: true}
	}
	s := open()
	values := map[string]coordinator.ImportedManifest{}
	for _, id := range []string{asker, wanted} {
		values[id] = coordinator.ImportedManifest{Manifest: model.Manifest{ID: id, Owner: model.OperatorUser, State: model.StateActive, Title: id}, Digest: id}
	}
	if _, err := s.Core.Database().SyncImportedManifests(values, true); err != nil {
		t.Fatal(err)
	}
	subject := model.ItemPrincipal(asker)
	for _, level := range []model.AccessLevel{model.AccessView, model.AccessMessage, model.AccessView} {
		if _, err := s.accessRequests.record(s.Core.Database(), subject, wanted, "/test", level, model.AccessNone); err != nil {
			t.Fatal(err)
		}
	}
	// A record a crash or an older build left unreadable.
	if err := s.Core.Database().UpdateProjections([]coordinator.ProjectionUpdate{
		{Projection: accessRequestsProjection, Key: "item:x/y", Value: []byte(`{"subject":`)},
		{Projection: accessRequestsProjection, Key: "item:x/z", Value: []byte(`{"subject":"item:other","item_id":"z"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	s.Core.Close()

	s = open()
	requests, err := s.pendingAccessRequests(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || requests[0].Subject != subject || requests[0].ItemId != wanted || model.AccessLevel(requests[0].Needed) != model.AccessMessage || requests[0].Refusals != 3 {
		t.Fatalf("after a restart: %v", requests)
	}
	raw, err := s.Core.Database().ListProjection(accessRequestsProjection)
	if err != nil || len(raw) != 1 {
		t.Fatalf("malformed records kept: %v %v", raw, err)
	}
	if found, err := s.accessRequests.forget(s.Core.Database(), subject, wanted); err != nil || !found {
		t.Fatalf("forget: %v %v", found, err)
	}
	s.Core.Close()
	if requests, err := open().pendingAccessRequests(t.Context(), ""); err != nil || len(requests) != 0 {
		t.Fatalf("a dismissed request came back: %v %v", requests, err)
	}
}

// The requests are bounded: the oldest go.
func TestAccessRequestsAreBounded(t *testing.T) {
	s, owner, _, _ := authorizationFixture(t)
	database := s.Core.Database()
	for i := range maxAccessRequests + 3 {
		if _, err := s.accessRequests.record(database, model.ItemPrincipal(owner), model.ItemPrincipal(string(rune('a'+i%26)))+string(rune(i)), "/test", model.AccessView, model.AccessNone); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := database.ListProjection(accessRequestsProjection)
	if err != nil || len(raw) != maxAccessRequests {
		t.Fatalf("stored %d requests: %v", len(raw), err)
	}
}
