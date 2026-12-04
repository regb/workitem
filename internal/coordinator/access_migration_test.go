package coordinator

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

func TestAccessMigration(t *testing.T) {
	const item = "01M25KWJPX294GB4MV933SGA1A"
	for old, want := range map[int]model.AccessLevel{1: model.AccessView, 2: model.AccessMessage, 3: model.AccessControl, 4: model.AccessControl, 5: model.AccessManage} {
		t.Run(fmt.Sprint(old), func(t *testing.T) {
			root := t.TempDir()
			db, err := OpenDatabase(root)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC().Truncate(time.Second)
			record := map[string]any{"id": "original", "subject": model.ItemPrincipal(item), "item_id": item, "level": old, "granted_by": model.OperatorUser, "granted_at": at}
			if err := db.db.Update(func(tx *bolt.Tx) error {
				if err := tx.Bucket(bucketMeta).Put(keySchemaVersion, encodeUint64(8)); err != nil {
					return err
				}
				return putProjectionValue(tx, AccessProjection, "original", record)
			}); err != nil {
				t.Fatal(err)
			}
			db.Close()
			db, err = OpenDatabase(root)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			got, err := db.AccessEntries()
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].ID != "original" || got[0].Target != (model.AccessTarget{Kind: model.AccessTargetItem, ID: item}) || got[0].Level != want || !got[0].GrantedAt.Equal(at) || got[0].GrantedBy != model.OperatorUser {
				t.Fatalf("migration: %+v", got)
			}
		})
	}
}
func TestAccessMigrationRefusesMalformedRecords(t *testing.T) {
	const item = "01M25KWJPX294GB4MV933SGA1A"
	for _, raw := range []string{
		`{`,
		`{"subject":"item:` + item + `","item_id":"bad","level":1}`,
		`{"subject":"user:operator","item_id":"` + item + `","level":1}`,
		`{"subject":"item:` + item + `","item_id":"` + item + `","level":6}`,
		`{"subject":"item:` + item + `","target":{"kind":"item","id":"bad"},"level":1}`,
		`{"subject":"item:` + item + `","target":{"kind":"branch","id":"main"},"level":1}`,
	} {
		t.Run(raw, func(t *testing.T) {
			root := t.TempDir()
			db, err := OpenDatabase(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.db.Update(func(tx *bolt.Tx) error {
				if err := tx.Bucket(bucketMeta).Put(keySchemaVersion, encodeUint64(8)); err != nil {
					return err
				}
				b, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(AccessProjection))
				if err != nil {
					return err
				}
				return b.Put([]byte("bad"), []byte(raw))
			}); err != nil {
				t.Fatal(err)
			}
			db.Close()
			db, err = OpenDatabase(root)
			if err == nil {
				db.Close()
				t.Fatal("malformed access record accepted")
			}
		})
	}
}

// Agents request merges and their owners merge: registering a repository
// gives no agent write on its integration branch, and the defaults step 1
// created are removed when the database opens, while a person's own grant
// stays.
func TestIntegrationBranchDefaultsAreRemoved(t *testing.T) {
	root := t.TempDir()
	db, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterRepository(repositoryTestCommand(importTestID, "repo")); err != nil {
		t.Fatal(err)
	}
	if entries, err := db.AccessEntries(); err != nil || len(entries) != 0 {
		t.Fatalf("registration granted: %+v %v", entries, err)
	}
	main := model.AccessTarget{Kind: model.AccessTargetBranch, ID: "main", RepositoryID: importTestID}
	stale := model.AccessEntry{ID: "default-main", Subject: model.EveryItemPrincipal, Target: main, Level: model.AccessWrite, GrantedBy: model.SystemActor, GrantedAt: time.Now().UTC()}
	if err := db.db.Update(func(tx *bolt.Tx) error { return putProjectionValue(tx, AccessProjection, stale.ID, stale) }); err != nil {
		t.Fatal(err)
	}
	kept, err := db.GrantAccess(model.AccessEntry{Subject: model.ItemPrincipal(importTestID), Target: main, Level: model.AccessWrite, GrantedBy: model.OperatorUser, GrantedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = OpenDatabase(root); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	entries, err := db.AccessEntries()
	if err != nil || len(entries) != 1 || entries[0].ID != kept.ID {
		t.Fatalf("after opening: %+v %v", entries, err)
	}
}
func TestAccessMigrationEveryItemTarget(t *testing.T) {
	root := t.TempDir()
	db, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"id":"wild","subject":"item:*","item_id":"*","level":2}`)
	if err := db.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bucketMeta).Put(keySchemaVersion, encodeUint64(8)); err != nil {
			return err
		}
		return putProjectionValue(tx, AccessProjection, "wild", raw)
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	entries, err := db.AccessEntries()
	if err != nil || len(entries) != 1 || entries[0].Target.Kind != model.AccessTargetEveryItem || entries[0].Level != model.AccessMessage {
		t.Fatalf("wildcard migration: %+v %v", entries, err)
	}
}
