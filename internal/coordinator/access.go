package coordinator

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

// AccessProjection holds what items' agents may do to other items, as
// people granted it.
const AccessProjection = "access_entries"

// legacyDefaultAccessID names the entry installations used to start with:
// every item's agent could manage every item. Agents now start with access
// only to their own item and what it delegated, and what a person grants.
const legacyDefaultAccessID = "default-every-item"

// removeLegacyDefaultAccess deletes that entry, as wi recorded it, when the
// database opens.
func removeLegacyDefaultAccess(tx *bolt.Tx) error {
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(AccessProjection))
	if bucket == nil {
		return nil
	}
	raw := bucket.Get([]byte(legacyDefaultAccessID))
	if raw == nil {
		return nil
	}
	var entry model.AccessEntry
	if err := json.Unmarshal(raw, &entry); err != nil || entry.GrantedBy != model.SystemActor {
		return nil
	}
	return bucket.Delete([]byte(legacyDefaultAccessID))
}

// pruneExpiredAccess deletes the entries that have ended at now. An entry
// that does not decode is left for AccessEntries to report.
func pruneExpiredAccess(tx *bolt.Tx, now time.Time) error {
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(AccessProjection))
	if bucket == nil {
		return nil
	}
	expired := [][]byte{}
	err := bucket.ForEach(func(key, raw []byte) error {
		var entry model.AccessEntry
		if json.Unmarshal(raw, &entry) == nil && entry.Expired(now) {
			expired = append(expired, append([]byte(nil), key...))
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, key := range expired {
		if err := bucket.Delete(key); err != nil {
			return err
		}
	}
	return nil
}

// deleteTargetAccessTx deletes every entry on a target that is deleted.
func deleteTargetAccessTx(tx *bolt.Tx, target model.AccessTarget) error {
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(AccessProjection))
	if bucket == nil {
		return nil
	}
	keys := [][]byte{}
	err := bucket.ForEach(func(key, raw []byte) error {
		var entry model.AccessEntry
		if json.Unmarshal(raw, &entry) == nil && entry.Target == target {
			keys = append(keys, append([]byte(nil), key...))
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := bucket.Delete(key); err != nil {
			return err
		}
	}
	return nil
}

// AccessEntries lists the entries in force, oldest first: an entry whose
// expiry has passed grants nothing and is left out.
func (d *Database) AccessEntries() ([]model.AccessEntry, error) {
	return d.accessEntriesAt(time.Now())
}

func (d *Database) accessEntriesAt(now time.Time) ([]model.AccessEntry, error) {
	raw, err := d.ListProjection(AccessProjection)
	if err != nil {
		return nil, err
	}
	out := []model.AccessEntry{}
	for _, data := range raw {
		var entry model.AccessEntry
		if err := json.Unmarshal(data, &entry); err != nil {
			return nil, err
		}
		if err := entry.Validate(); err != nil {
			return nil, fmt.Errorf("access entry %s: %w", entry.ID, err)
		}
		if !entry.Expired(now) {
			out = append(out, entry)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].GrantedAt.Equal(out[j].GrantedAt) {
			return out[i].GrantedAt.Before(out[j].GrantedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// GrantAccess records an entry. A subject has one entry per target: granting
// again replaces its level and its expiry, so a grant without one lasts until
// revoked. Entries that have expired are deleted on the way.
func (d *Database) GrantAccess(entry model.AccessEntry) (model.AccessEntry, error) {
	if err := entry.Validate(); err != nil {
		return model.AccessEntry{}, apperr.Invalidf("%v", err)
	}
	now := time.Now()
	if entry.Expired(now) {
		return model.AccessEntry{}, apperr.Invalidf("access expiry %s has passed", entry.ExpiresAt.Format(time.RFC3339))
	}
	entry.ID = accessEntryID(entry.Subject, entry.Target)
	err := d.updateNotify(func(tx *bolt.Tx) error {
		if err := pruneExpiredAccess(tx, now); err != nil {
			return err
		}
		return putProjectionValue(tx, AccessProjection, entry.ID, entry)
	})
	return entry, err
}

// RevokeAccess removes an entry. One that has expired is gone already.
func (d *Database) RevokeAccess(id string) error {
	return d.updateNotify(func(tx *bolt.Tx) error {
		if err := pruneExpiredAccess(tx, time.Now()); err != nil {
			return err
		}
		bucket := tx.Bucket(bucketProjections).Bucket([]byte(AccessProjection))
		if bucket == nil || bucket.Get([]byte(id)) == nil {
			return apperr.NotFoundf("access entry %s not found", id)
		}
		return bucket.Delete([]byte(id))
	})
}
