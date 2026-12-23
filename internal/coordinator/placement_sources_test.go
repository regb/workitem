package coordinator

import (
	"encoding/json"
	"testing"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

func TestPlacementSourceHistorySurvivesRestart(t *testing.T) {
	db, root := itemDatabase(t)
	source := model.PlacementSource{Driver: "directory", Config: json.RawMessage(`{"dir":"/private/slots"}`), Command: []string{"/trusted/directory"}, Path: "/pinned/path"}
	for i := 0; i < 2; i++ {
		if err := db.RememberPlacementSource(source); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	sources, err := reopened.PlacementSources()
	if err != nil || len(sources) != 1 || sources[0].Driver != "directory" || sources[0].Command[0] != "/trusted/directory" || sources[0].Path != "/pinned/path" {
		t.Fatal(sources, err)
	}
}

// A built-in sandbox driver runs without a command; any other needs one.
func TestBuiltInPlacementSourcesNeedNoCommand(t *testing.T) {
	db, _ := itemDatabase(t)
	if err := db.RememberPlacementSource(model.PlacementSource{Driver: "seatbelt", Config: json.RawMessage(`{"dir":"/slots"}`)}); err != nil {
		t.Fatal(err)
	}
	for _, source := range []model.PlacementSource{{Driver: "directory"}, {Driver: "host"}} {
		if err := db.RememberPlacementSource(source); err == nil {
			t.Fatalf("%+v accepted", source)
		}
	}
}
func TestMalformedPlacementSourceHistoryFailsClosed(t *testing.T) {
	db, _ := itemDatabase(t)
	if err := db.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(placementSourcesProjection))
		if err != nil {
			return err
		}
		return bucket.Put([]byte("malformed"), []byte(`{"driver":"directory"}`))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PlacementSources(); err == nil {
		t.Fatal("malformed discovery history was ignored")
	}
}
func TestPlacementInstallationOwnerIsStable(t *testing.T) {
	db, _ := itemDatabase(t)
	first, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{InitializeOwner: true})
	if err != nil || first.Owner == "" {
		t.Fatal(first, err)
	}
	second, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{InitializeOwner: true})
	if err != nil || second.Owner != first.Owner || second.Revision != first.Revision {
		t.Fatal(first, second, err)
	}
}
