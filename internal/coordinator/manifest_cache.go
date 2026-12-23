package coordinator

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

// manifestCache keeps the manifest projection decoded. The stored bytes stay
// the truth: a snapshot belongs to one database transaction, and a reader in
// a later one compares every record with the bytes it was decoded from, and
// decodes only those that differ. No writer has to tell the cache what it
// changed, and a reader never sees state older than its own transaction's.
type manifestCache struct {
	latest atomic.Pointer[manifestSnapshot]
}

// manifestSnapshot is the projection as of one transaction. It is immutable
// and shared: what leaves this file is a clone.
type manifestSnapshot struct {
	txid int
	// repositories are the stored repository records, which manifests show
	// parts of.
	repositories []byte
	// entries are in ID order, the bucket's own.
	entries []*manifestEntry
}

type manifestEntry struct {
	id       string
	raw      []byte
	manifest model.Manifest
	// err is why the manifest's repository could not be resolved.
	err error
}

func (s *manifestSnapshot) find(id string) *manifestEntry {
	if s == nil {
		return nil
	}
	at, found := slices.BinarySearchFunc(s.entries, id, func(e *manifestEntry, id string) int { return strings.Compare(e.id, id) })
	if !found {
		return nil
	}
	return s.entries[at]
}

// manifestSnapshot returns the manifests as tx sees them.
func (d *Database) manifestSnapshot(tx *bolt.Tx) (*manifestSnapshot, error) {
	previous := d.manifests.latest.Load()
	// A write transaction may have changed records already, and may yet be
	// rolled back: its ID names no state.
	if previous != nil && !tx.Writable() && previous.txid == tx.ID() {
		return previous, nil
	}
	next := &manifestSnapshot{txid: tx.ID()}
	projections := tx.Bucket(bucketProjections)
	byID, stored, err := repositoriesTx(projections)
	if err != nil {
		return nil, err
	}
	next.repositories = stored
	var old []*manifestEntry
	sameRepositories := false
	if previous != nil {
		old, sameRepositories = previous.entries, bytes.Equal(previous.repositories, stored)
		next.entries = make([]*manifestEntry, 0, len(old)+1)
	}
	if bucket := projections.Bucket([]byte(ManifestProjection)); bucket != nil {
		err = bucket.ForEach(func(key, value []byte) error {
			if value == nil {
				return nil
			}
			// Both are in key order.
			for len(old) > 0 && old[0].id < string(key) {
				old = old[1:]
			}
			var entry *manifestEntry
			if len(old) > 0 && old[0].id == string(key) && bytes.Equal(old[0].raw, value) {
				if sameRepositories {
					next.entries = append(next.entries, old[0])
					return nil
				}
				entry = &manifestEntry{id: old[0].id, raw: old[0].raw, manifest: old[0].manifest}
			} else {
				entry = &manifestEntry{id: string(key), raw: bytes.Clone(value)}
				if err := json.Unmarshal(entry.raw, &entry.manifest); err != nil {
					return fmt.Errorf("decode manifest projection %s: %w", key, err)
				}
			}
			if id := entry.manifest.Repository.ID; id != "" {
				if repository, found := byID[id]; !found {
					entry.err = fmt.Errorf("repository %s is not registered", id)
				} else {
					entry.err = d.applyRepository(&entry.manifest.Repository, repository)
				}
			}
			next.entries = append(next.entries, entry)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if !tx.Writable() {
		for previous == nil || previous.txid < next.txid {
			if d.manifests.latest.CompareAndSwap(previous, next) {
				break
			}
			previous = d.manifests.latest.Load()
		}
	}
	return next, nil
}

// repositoriesTx reads the registered repositories by ID, and their stored
// records as one value to compare.
func repositoriesTx(projections *bolt.Bucket) (map[string]model.OwnedRepository, []byte, error) {
	byID := map[string]model.OwnedRepository{}
	var stored []byte
	bucket := projections.Bucket([]byte(RepositoryProjection))
	if bucket == nil {
		return byID, nil, nil
	}
	err := bucket.ForEach(func(key, value []byte) error {
		if value == nil {
			return nil
		}
		stored = append(append(append(stored, key...), value...), 0)
		repository, err := decodeRepository(value)
		byID[repository.ID] = repository
		return err
	})
	return byID, stored, err
}

// manifestsTx returns the manifests tx sees that keep accepts, or all of
// them, in ID order. They are the caller's to change.
func (d *Database) manifestsTx(tx *bolt.Tx, keep func(*model.Manifest) bool) ([]model.Manifest, error) {
	snapshot, err := d.manifestSnapshot(tx)
	if err != nil {
		return nil, err
	}
	manifests := []model.Manifest{}
	if keep == nil {
		manifests = make([]model.Manifest, 0, len(snapshot.entries))
	}
	for _, entry := range snapshot.entries {
		if keep == nil || keep(&entry.manifest) {
			manifests = append(manifests, entry.manifest.Clone())
		}
	}
	return manifests, nil
}

// ListManifests returns every item's manifest in ID order. They are the
// caller's to change.
func (d *Database) ListManifests() ([]model.Manifest, error) {
	var snapshot *manifestSnapshot
	err := d.db.View(func(tx *bolt.Tx) error {
		var err error
		snapshot, err = d.manifestSnapshot(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	manifests := make([]model.Manifest, 0, len(snapshot.entries))
	for _, entry := range snapshot.entries {
		if entry.err != nil {
			return nil, entry.err
		}
		manifests = append(manifests, entry.manifest.Clone())
	}
	return manifests, nil
}
