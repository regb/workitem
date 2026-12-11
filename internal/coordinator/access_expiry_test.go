package coordinator

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

const (
	expiryGrantee = "item:01M9K8N51J2RVVWKF0PXF8DSMB"
	expiryTarget  = "01M4XFD36PDV1WPW7J72N9EWWM"
)

func expiringEntry(granted, ends time.Time) model.AccessEntry {
	return model.AccessEntry{Subject: expiryGrantee, Target: model.AccessTarget{Kind: model.AccessTargetItem, ID: expiryTarget}, Level: model.AccessMessage, GrantedBy: model.OperatorUser, GrantedAt: granted, ExpiresAt: &ends}
}

// putAccessRaw stores an entry's bytes as they are, as an older or damaged
// database might hold them.
func putAccessRaw(t *testing.T, db *Database, id, raw string) {
	t.Helper()
	if err := db.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(AccessProjection))
		if err != nil {
			return err
		}
		return bucket.Put([]byte(id), []byte(raw))
	}); err != nil {
		t.Fatal(err)
	}
}

func rawAccessKeys(t *testing.T, db *Database) []string {
	t.Helper()
	keys := []string{}
	if err := db.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketProjections).Bucket([]byte(AccessProjection))
		if bucket == nil {
			return nil
		}
		return bucket.ForEach(func(key, _ []byte) error { keys = append(keys, string(key)); return nil })
	}); err != nil {
		t.Fatal(err)
	}
	return keys
}

// An expiring entry is in force until its instant, then grants nothing: it
// is left out of the entries every check reads, revoking it finds nothing,
// and the next write deletes it.
func TestAccessEntriesExpire(t *testing.T) {
	db, err := OpenDatabase(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	granted, err := db.GrantAccess(expiringEntry(now, now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if granted.ExpiresAt == nil || !granted.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("granted: %+v", granted)
	}
	at := func(when time.Time) int {
		t.Helper()
		entries, err := db.accessEntriesAt(when)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	if at(now) != 1 || at(now.Add(time.Hour-time.Nanosecond)) != 1 || at(now.Add(time.Hour)) != 0 {
		t.Fatal("the entry is not in force exactly until its expiry")
	}
	// A clock set back before the grant still finds it in force: expiry
	// bounds it, the grant time does not.
	if at(now.Add(-time.Hour)) != 1 {
		t.Fatal("a clock set back hid the entry")
	}

	// An entry that has expired, as one stored an hour ago would be.
	stale := expiringEntry(now.Add(-2*time.Hour), now.Add(-time.Hour))
	stale.Target.ID = "01M4RGTJXPRJCEVN3TZVE18W5X"
	stale.ID = accessEntryID(stale.Subject, stale.Target)
	if err := db.db.Update(func(tx *bolt.Tx) error { return putProjectionValue(tx, AccessProjection, stale.ID, stale) }); err != nil {
		t.Fatal(err)
	}
	entries, err := db.AccessEntries()
	if err != nil || len(entries) != 1 || entries[0].ID != granted.ID {
		t.Fatalf("entries in force: %+v %v", entries, err)
	}
	if err := db.RevokeAccess(stale.ID); !errors.Is(err, apperr.NotFound) {
		t.Fatalf("revoking an expired entry: %v", err)
	}
	if keys := rawAccessKeys(t, db); len(keys) != 2 {
		t.Fatalf("a refused revoke changed the store: %v", keys)
	}
	// Granting again replaces the entry, expiry included: without one it
	// lasts until revoked. The write deletes the expired entry.
	forever := expiringEntry(now, now)
	forever.ExpiresAt = nil
	if _, err := db.GrantAccess(forever); err != nil {
		t.Fatal(err)
	}
	if keys := rawAccessKeys(t, db); len(keys) != 1 || keys[0] != granted.ID {
		t.Fatalf("stored after a grant: %v", keys)
	}
	if entries, _ := db.accessEntriesAt(now.AddDate(10, 0, 0)); len(entries) != 1 || entries[0].ExpiresAt != nil {
		t.Fatalf("regranted without expiry: %+v", entries)
	}

	// A grant that has ended already, or ends before it starts, is refused.
	if _, err := db.GrantAccess(expiringEntry(now.Add(-2*time.Hour), now.Add(-time.Hour))); !errors.Is(err, apperr.Invalid) {
		t.Fatalf("granting a past expiry: %v", err)
	}
	if _, err := db.GrantAccess(expiringEntry(now, now.Add(-time.Second))); !errors.Is(err, apperr.Invalid) {
		t.Fatalf("granting an expiry before the grant: %v", err)
	}
}

// Opening the database deletes expired entries and keeps the rest.
func TestOpeningDeletesExpiredAccess(t *testing.T) {
	root := t.TempDir()
	db, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	live, err := db.GrantAccess(expiringEntry(now, now.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	stale := expiringEntry(now.Add(-2*time.Hour), now.Add(-time.Hour))
	stale.Subject = "item:01M4RGTJXPRJCEVN3TZVE18W5X"
	stale.ID = accessEntryID(stale.Subject, stale.Target)
	if err := db.db.Update(func(tx *bolt.Tx) error { return putProjectionValue(tx, AccessProjection, stale.ID, stale) }); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = OpenDatabase(root); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if keys := rawAccessKeys(t, db); len(keys) != 1 || keys[0] != live.ID {
		t.Fatalf("stored after opening: %v", keys)
	}
}

// A malformed expiry fails reading, as any malformed entry does, rather
// than granting for good. Pruning deletes one whose expiry decodes and has
// passed, since it grants nothing either way, and leaves the rest for that
// report.
func TestMalformedAccessExpiry(t *testing.T) {
	entry := func(expiry string) string {
		return `{"id":"x","subject":"` + expiryGrantee + `","target":{"kind":"item","id":"` + expiryTarget + `"},"level":2,"granted_by":"user:local","granted_at":"2126-12-11T20:00:00Z","expires_at":` + expiry + `}`
	}
	for name, tt := range map[string]struct {
		raw    string
		pruned bool
	}{
		"not a time":       {entry(`"soon"`), false},
		"wrong type":       {entry(`3600`), false},
		"before the grant": {entry(`"2126-12-11T19:00:00Z"`), false},
		"passed":           {entry(`"2026-01-01T00:00:00Z"`), true},
		"zero":             {entry(`"0001-01-01T00:00:00Z"`), true},
	} {
		t.Run(name, func(t *testing.T) {
			db, err := OpenDatabase(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			putAccessRaw(t, db, "x", tt.raw)
			if _, err := db.AccessEntries(); err == nil {
				t.Fatal("a malformed expiry was read")
			}
			if _, err := db.GrantAccess(expiringEntry(time.Now(), time.Now().Add(time.Hour))); err != nil {
				t.Fatal(err)
			}
			kept := strings.Contains(strings.Join(rawAccessKeys(t, db), ","), "x")
			if kept == tt.pruned {
				t.Fatalf("pruned: %v, want %v", !kept, tt.pruned)
			}
			if _, err := db.AccessEntries(); (err == nil) != tt.pruned {
				t.Fatalf("reading after the grant: %v", err)
			}
		})
	}
}
