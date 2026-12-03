package store_test

import (
	"context"
	"testing"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/store"
	"github.com/regb/workitem/internal/testutil"
)

func TestManifestAboutRoundTripAndAbsence(t *testing.T) {
	for _, about := range []*model.ItemAbout{nil, {ItemID: testutil.ID(t, 100)}, {ItemID: testutil.ID(t, 100), Revision: "r2"}} {
		st := store.New(t.TempDir())
		m := manifest(t, testutil.ID(t, 101), "About", testutil.Time())
		m.About = about
		if err := st.CreateItem(context.Background(), m); err != nil {
			t.Fatal(err)
		}
		loaded, err := store.New(st.Root).LoadManifest(m.ID)
		if err != nil {
			t.Fatal(err)
		}
		if (loaded.About == nil) != (about == nil) || about != nil && *loaded.About != *about {
			t.Fatalf("about round trip: got %v want %v", loaded.About, about)
		}
	}
}

func TestManifestRejectsMalformedAboutTarget(t *testing.T) {
	for _, id := range []string{"", "../escape", "not-an-item"} {
		m := manifest(t, testutil.ID(t, 101), "About", testutil.Time())
		m.About = &model.ItemAbout{ItemID: id, Revision: "r1"}
		if _, err := store.NormalizeManifest(m); err == nil {
			t.Fatalf("accepted malformed about target %q", id)
		}
	}
}
