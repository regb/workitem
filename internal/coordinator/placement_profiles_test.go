package coordinator

import (
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
	"strings"
	"testing"
)

func TestPlacementProfilePersistenceAndFencing(t *testing.T) {
	db, root := itemDatabase(t)
	p := model.LocalPlacementProfile()
	p.Name = "development"
	revision := uint64(0)
	oneWinner(t, 8, func(_ int) error {
		_, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Put: &p, ExpectedRevision: &revision})
		return err
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	record, err := reopened.PlacementProfiles()
	if err != nil || record.Revision != 1 {
		t.Fatal(record, err)
	}
	if got, ok := record.Find(p.Name); !ok || got.Driver != "host" {
		t.Fatal(got, ok)
	}
}
func TestPlacementProfileMalformedStateFailsClosed(t *testing.T) {
	for _, raw := range []string{`{`, `{"revision":0}`, `{"revision":1,"profiles":[{"name":"../escape"}]}`, `{"revision":1,"repository_defaults":{"../escape":"local"}}`} {
		t.Run(raw, func(t *testing.T) {
			db, _ := itemDatabase(t)
			if err := db.db.Update(func(tx *bolt.Tx) error {
				bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(PlacementProfilesProjection))
				if err != nil {
					return err
				}
				return bucket.Put([]byte(placementProfilesKey), []byte(raw))
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.PlacementProfiles(); err == nil {
				t.Fatal("malformed state read as empty")
			}
			p := model.LocalPlacementProfile()
			p.Name = "valid"
			if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Put: &p}); err == nil {
				t.Fatal("malformed state overwritten")
			}
		})
	}
}

func TestPlacementProfileRecords(t *testing.T) {
	db, _ := itemDatabase(t)
	p := model.LocalPlacementProfile()
	p.Name = "development"
	record, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Put: &p, Actor: model.OperatorUser})
	if err != nil || record.Revision != 1 {
		t.Fatal(record, err)
	}
	stale := uint64(0)
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Put: &p, ExpectedRevision: &stale}); err == nil {
		t.Fatal("stale update accepted")
	}
	repo := "01M918HJDBAPYAQCA7WGHTX4WY"
	record, err = db.ChangePlacementProfile(ChangePlacementProfileCommand{RepositoryID: repo, DefaultProfile: p.Name})
	if err != nil || record.RepositoryDefaults[repo] != p.Name {
		t.Fatal(record, err)
	}
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Remove: p.Name}); err == nil {
		t.Fatal("removed repository default")
	}
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{RepositoryID: repo}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Remove: p.Name}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Remove: "local"}); err == nil {
		t.Fatal("removed built-in")
	}
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{SetDefault: true, DefaultProfile: p.Name}); err == nil {
		t.Fatal("a missing profile became the installation's default")
	}
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Put: &p}); err != nil {
		t.Fatal(err)
	}
	record, err = db.ChangePlacementProfile(ChangePlacementProfileCommand{SetDefault: true, DefaultProfile: p.Name})
	if err != nil || record.DefaultFor(repo) != p.Name {
		t.Fatal(record, err)
	}
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Remove: p.Name}); err == nil {
		t.Fatal("removed the installation's default")
	}
	record, err = db.ChangePlacementProfile(ChangePlacementProfileCommand{RepositoryID: repo, DefaultProfile: "local"})
	if err != nil || record.DefaultFor(repo) != "local" || record.DefaultFor("") != p.Name {
		t.Fatal(record, err)
	}
	record, err = db.ChangePlacementProfile(ChangePlacementProfileCommand{SetDefault: true})
	if err != nil || record.DefaultFor("") != "local" {
		t.Fatal(record, err)
	}
	p.Name = "local"
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Put: &p}); err == nil {
		t.Fatal("replaced built-in")
	}
}

// Profiles stored when a profile said its reuse still load: the value is
// ignored, and dropped when the profiles are next written.
func TestPlacementProfileWithOldReuseFieldLoads(t *testing.T) {
	db, _ := itemDatabase(t)
	raw := `{"revision":1,"profiles":[{"name":"box","driver":"directory","checkout_mode":"clone","isolation":"none","reuse":"none"},{"name":"warm","driver":"directory","checkout_mode":"clone","isolation":"none","reuse":"slot"}]}`
	if err := db.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(PlacementProfilesProjection))
		if err != nil {
			return err
		}
		return bucket.Put([]byte(placementProfilesKey), []byte(raw))
	}); err != nil {
		t.Fatal(err)
	}
	record, err := db.PlacementProfiles()
	if err != nil || len(record.Profiles) != 2 {
		t.Fatal(record, err)
	}
	p := model.LocalPlacementProfile()
	p.Name = "other"
	if _, err := db.ChangePlacementProfile(ChangePlacementProfileCommand{Put: &p}); err != nil {
		t.Fatal(err)
	}
	if err := db.db.View(func(tx *bolt.Tx) error {
		stored := tx.Bucket(bucketProjections).Bucket([]byte(PlacementProfilesProjection)).Get([]byte(placementProfilesKey))
		if strings.Contains(string(stored), `"reuse"`) {
			t.Fatalf("the old reuse field was written again: %s", stored)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
