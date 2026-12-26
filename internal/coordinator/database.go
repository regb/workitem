package coordinator

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/apperr"
	"os"
	"path/filepath"
	"sort"
	"sync/atomic"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/pricing"
	bolt "go.etcd.io/bbolt"
)

const (
	SchemaVersion = 9
	DatabaseFile  = "wi.db"
	// SyncVariable set to "off" in the daemon's environment keeps it from
	// flushing its database to disk on each commit: for throwaway daemons,
	// such as the test suite's, whose data need not survive a crash. On
	// macOS each flush is a full disk-cache flush (F_FULLFSYNC), which
	// serializes every process on the machine; tests running many daemons
	// at once spend most of their time waiting on it.
	SyncVariable = "WI_DATABASE_SYNC"
)

var (
	bucketMeta           = []byte("meta")
	bucketCommands       = []byte("commands")
	bucketEvents         = []byte("domain_events")
	bucketEventIDs       = []byte("domain_event_ids")
	bucketRevisions      = []byte("item_revisions")
	bucketProjections    = []byte("projections")
	bucketReviewRecords  = []byte("review_records")
	bucketImportSources  = []byte("import_sources")
	bucketSourceOffsets  = []byte("source_offsets")
	bucketDomainCommands = []byte("domain_commands")
	bucketPendingWrites  = []byte("pending_native_writes")
	bucketSchedules      = []byte("schedules")
	keySchemaVersion     = []byte("schema_version")
	keyGlobalSequence    = []byte("global_sequence")
)

type Database struct {
	path string
	db   timedBolt
	// slow logs the writes that took long.
	slow *slowWrites
	// changes wakes readers waiting for item changes (changes_wait).
	changes *changeLog
	// observations holds when reconciliation last confirmed each stored agent
	// observation that it did not need to rewrite.
	observations observationClock
	// priceTable is the stored model prices, or those of the build.
	priceTable atomic.Pointer[pricing.Table]
	// manifests are the decoded manifests, for reads of many of them.
	manifests manifestCache
	// contents is what filled the database when last measured.
	contents atomic.Pointer[DatabaseUsage]
	// prunedEvents is the sequence PruneRuntimeEvents resumes from.
	prunedEvents atomic.Uint64
}

type DatabaseStatus struct {
	Path           string `json:"path"`
	SchemaVersion  uint64 `json:"schema_version"`
	GlobalSequence uint64 `json:"global_sequence"`
}

type Command struct {
	ID               string          `json:"id"`
	ProtocolVersion  int             `json:"protocol_version"`
	Type             string          `json:"type"`
	Actor            string          `json:"actor"`
	ItemID           string          `json:"item_id,omitempty"`
	ExpectedRevision *uint64         `json:"expected_revision,omitempty"`
	Payload          json.RawMessage `json:"payload,omitempty"`
	ReceivedAt       time.Time       `json:"received_at"`
	// eventIsReceipt stores no receipt for a command of one event: a retry
	// is answered from the event, found by its ID. Runtimes report events by
	// the million, and a receipt would store each a second time.
	eventIsReceipt bool
}

type PendingEvent struct {
	ID        string          `json:"id"`
	ItemID    string          `json:"item_id,omitempty"`
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp"`
	Actor     string          `json:"actor"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

type DomainEvent struct {
	Sequence     uint64    `json:"sequence"`
	ID           string    `json:"id"`
	ItemID       string    `json:"item_id,omitempty"`
	ItemRevision uint64    `json:"item_revision,omitempty"`
	Type         string    `json:"type"`
	Timestamp    time.Time `json:"timestamp"`
	Actor        string    `json:"actor"`
	// For and Cause complete the actor: the user it acted for, and what led
	// to it (see model.Origin).
	For         string          `json:"for,omitempty"`
	Cause       string          `json:"cause,omitempty"`
	CausationID string          `json:"causation_id"`
	Payload     json.RawMessage `json:"payload,omitempty"`
}

// toModelEvent adapts a compact domain event to the public model.Event
// used by durable-item views. Compact payloads are surfaced as event data when
// they decode to an object.
func (e DomainEvent) toModelEvent() model.Event {
	event := model.Event{Time: e.Timestamp, Type: e.Type, Actor: e.Actor, For: e.For, Cause: e.Cause}
	if len(e.Payload) > 0 {
		var data map[string]any
		if json.Unmarshal(e.Payload, &data) == nil {
			event.Data = data
		}
	}
	return event
}

type ProjectionUpdate struct {
	Projection string          `json:"projection"`
	Key        string          `json:"key"`
	Value      json.RawMessage `json:"value,omitempty"`
	Delete     bool            `json:"delete,omitempty"`
}

type CommitResult struct {
	CommandID     string        `json:"command_id"`
	Events        []DomainEvent `json:"events"`
	FinalSequence uint64        `json:"final_sequence"`
	ItemRevision  uint64        `json:"item_revision,omitempty"`
	CommittedAt   time.Time     `json:"committed_at"`
	Duplicate     bool          `json:"duplicate,omitempty"`
}

func DatabasePath(dataRoot string) string { return filepath.Join(dataRoot, DatabaseFile) }

func OpenDatabase(dataRoot string) (*Database, error) {
	if dataRoot == "" {
		return nil, errors.New("data root is required")
	}
	if err := os.MkdirAll(dataRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create data root: %w", err)
	}
	if err := os.Chmod(dataRoot, 0o700); err != nil {
		return nil, fmt.Errorf("secure data root: %w", err)
	}
	path := DatabasePath(dataRoot)
	db, err := openBolt(path)
	if err != nil {
		return nil, fmt.Errorf("open coordinator database: %w", err)
	}
	db.NoSync = os.Getenv(SyncVariable) == "off"
	slow := newSlowWrites()
	result := &Database{path: path, db: timedBolt{db, slow}, slow: slow, changes: newChangeLog()}
	if err := result.backupBeforeUpgrade(); err != nil {
		db.Close()
		return nil, err
	}
	if err := result.initialize(); err != nil {
		db.Close()
		return nil, err
	}
	if err := result.loadModelPrices(); err != nil {
		db.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, fmt.Errorf("secure coordinator database: %w", err)
	}
	return result, nil
}

func (d *Database) Close() error {
	if d == nil || d.db.DB == nil {
		return nil
	}
	return d.db.Close()
}

func (d *Database) initialize() error {
	return d.db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketMeta, bucketCommands, bucketEvents, bucketEventIDs, bucketRevisions, bucketProjections, bucketImportSources, bucketSourceOffsets, bucketDomainCommands, bucketPendingWrites, bucketSchedules, bucketReviewRecords} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		projections := tx.Bucket(bucketProjections)
		if _, err := projections.CreateBucketIfNotExists([]byte(ManifestProjection)); err != nil {
			return err
		}
		meta := tx.Bucket(bucketMeta)
		schema := decodeUint64(meta.Get(keySchemaVersion))
		if schema > SchemaVersion {
			return fmt.Errorf("coordinator database schema %d is newer than supported schema %d", schema, SchemaVersion)
		}
		if schema == 5 {
			if err := upgradeSchema5To6(tx, time.Now().UTC()); err != nil {
				return fmt.Errorf("upgrade coordinator database schema 5 to 6: %w", err)
			}
			if err := meta.Put(keySchemaVersion, encodeUint64(6)); err != nil {
				return err
			}
			schema = 6
		}
		if schema == 6 {
			if err := upgradeSchema6To7(tx); err != nil {
				return fmt.Errorf("upgrade coordinator database schema 6 to 7: %w", err)
			}
			if err := meta.Put(keySchemaVersion, encodeUint64(7)); err != nil {
				return err
			}
			schema = 7
		}
		if schema == 7 {
			if err := upgradeSchema7To8(tx); err != nil {
				return fmt.Errorf("upgrade coordinator database schema 7 to 8: %w", err)
			}
			if err := meta.Put(keySchemaVersion, encodeUint64(8)); err != nil {
				return err
			}
			schema = 8
		}
		if schema == 8 {
			if err := removeLegacyDefaultAccess(tx); err != nil {
				return err
			}
			if err := upgradeSchema8To9(tx); err != nil {
				return fmt.Errorf("upgrade coordinator database schema 8 to 9: %w", err)
			}
			if err := meta.Put(keySchemaVersion, encodeUint64(9)); err != nil {
				return err
			}
			schema = 9
		}
		if schema > 0 && schema < SchemaVersion {
			return fmt.Errorf("coordinator database schema %d is older than supported schema %d", schema, SchemaVersion)
		}
		if schema == 0 || schema < SchemaVersion {
			if err := meta.Put(keySchemaVersion, encodeUint64(SchemaVersion)); err != nil {
				return err
			}
		}
		if err := removeLegacyDefaultAccess(tx); err != nil {
			return err
		}
		if err := pruneExpiredAccess(tx, time.Now()); err != nil {
			return err
		}
		if err := migrateSchedules(tx); err != nil {
			return fmt.Errorf("migrate schedules: %w", err)
		}
		if err := removeFormerPricesTx(tx); err != nil {
			return err
		}
		if err := migrateAPIMessagesTx(tx); err != nil {
			return fmt.Errorf("migrate message receipts: %w", err)
		}
		return removeIntegrationBranchDefaults(tx)
	})
}

func (d *Database) EventExists(eventID string) bool {
	if eventID == "" {
		return false
	}
	found := false
	_ = d.db.View(func(tx *bolt.Tx) error {
		found = tx.Bucket(bucketEventIDs).Get([]byte(eventID)) != nil
		return nil
	})
	return found
}

func (d *Database) Status() (DatabaseStatus, error) {
	status := DatabaseStatus{Path: d.path}
	err := d.db.View(func(tx *bolt.Tx) error {
		meta := tx.Bucket(bucketMeta)
		status.SchemaVersion = decodeUint64(meta.Get(keySchemaVersion))
		status.GlobalSequence = decodeUint64(meta.Get(keyGlobalSequence))
		return nil
	})
	return status, err
}

// Commit atomically records an idempotent command, appends globally ordered
// domain events, advances per-item revisions, and updates materialized
// projections. It is the storage primitive on which domain command handlers
// are built; clients never invoke it directly over the public daemon protocol.
func (d *Database) Commit(command Command, pending []PendingEvent, updates []ProjectionUpdate) (CommitResult, error) {
	return d.commit(command, pending, updates, nil)
}

func (d *Database) commit(command Command, pending []PendingEvent, updates []ProjectionUpdate, writeRecords func(*bolt.Tx) error) (CommitResult, error) {
	if command.ID == "" || command.Type == "" {
		return CommitResult{}, errors.New("command id and type are required")
	}
	var result CommitResult
	err := d.db.Update(func(tx *bolt.Tx) error {
		commands := tx.Bucket(bucketCommands)
		if command.eventIsReceipt {
			first, found, err := recordedEventTx(tx, pending[0].ID)
			if err != nil {
				return err
			}
			if found && first.CausationID == command.ID {
				result = CommitResult{CommandID: command.ID, Events: []DomainEvent{first}, FinalSequence: first.Sequence, ItemRevision: first.ItemRevision, Duplicate: true}
				return nil
			}
		} else if existing := commands.Get([]byte(command.ID)); existing != nil {
			if err := json.Unmarshal(existing, &result); err != nil {
				return fmt.Errorf("decode prior command outcome: %w", err)
			}
			result.Duplicate = true
			return nil
		}
		if writeRecords != nil {
			if err := writeRecords(tx); err != nil {
				return err
			}
		}
		revisions := tx.Bucket(bucketRevisions)
		currentRevision := decodeUint64(revisions.Get([]byte(command.ItemID)))
		if command.ExpectedRevision != nil && *command.ExpectedRevision != currentRevision {
			return apperr.Stalef("item revision conflict: expected %d, current %d", *command.ExpectedRevision, currentRevision)
		}
		meta, events, eventIDs := tx.Bucket(bucketMeta), tx.Bucket(bucketEvents), tx.Bucket(bucketEventIDs)
		sequence := decodeUint64(meta.Get(keyGlobalSequence))
		result = CommitResult{CommandID: command.ID, Events: make([]DomainEvent, 0, len(pending)), CommittedAt: time.Now().UTC()}
		for _, value := range pending {
			if value.ID == "" || value.Type == "" {
				return errors.New("event id and type are required")
			}
			if eventIDs.Get([]byte(value.ID)) != nil {
				return fmt.Errorf("%w %s", errDuplicateEvent, value.ID)
			}
			sequence++
			itemRevision := uint64(0)
			if value.ItemID != "" {
				itemRevision = decodeUint64(revisions.Get([]byte(value.ItemID))) + 1
				if err := revisions.Put([]byte(value.ItemID), encodeUint64(itemRevision)); err != nil {
					return err
				}
				if value.ItemID == command.ItemID {
					result.ItemRevision = itemRevision
				}
			}
			event := DomainEvent{Sequence: sequence, ID: value.ID, ItemID: value.ItemID, ItemRevision: itemRevision, Type: value.Type, Timestamp: value.Timestamp, Actor: value.Actor, CausationID: command.ID, Payload: value.Payload}
			encoded, err := json.Marshal(event)
			if err != nil {
				return err
			}
			if err := events.Put(encodeUint64(sequence), encoded); err != nil {
				return err
			}
			if err := eventIDs.Put([]byte(value.ID), encodeUint64(sequence)); err != nil {
				return err
			}
			result.Events = append(result.Events, event)
		}
		for _, update := range updates {
			if update.Projection == "" || update.Key == "" {
				return errors.New("projection and key are required")
			}
			projection, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(update.Projection))
			if err != nil {
				return err
			}
			if update.Delete {
				err = projection.Delete([]byte(update.Key))
			} else {
				err = projection.Put([]byte(update.Key), append([]byte(nil), update.Value...))
			}
			if err != nil {
				return err
			}
		}
		if err := meta.Put(keyGlobalSequence, encodeUint64(sequence)); err != nil {
			return err
		}
		result.FinalSequence = sequence
		if command.eventIsReceipt {
			return nil
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return err
		}
		return commands.Put([]byte(command.ID), encoded)
	})
	if err == nil && !result.Duplicate {
		ids := []string{command.ItemID}
		for _, event := range result.Events {
			ids = append(ids, event.ItemID)
		}
		if len(result.Events) > 0 || len(updates) > 0 {
			d.changes.record(eventItems(ids...)...)
		}
	}
	return result, err
}

const ManifestProjection = "manifests"

type ImportedManifest struct {
	Manifest model.Manifest
	Digest   string
}

type ManifestSyncResult struct {
	Imported       int      `json:"imported"`
	Unchanged      int      `json:"unchanged"`
	Removed        int      `json:"removed"`
	GlobalSequence uint64   `json:"global_sequence"`
	Warnings       []string `json:"warnings,omitempty"`
}

// SyncImportedManifests seeds the manifest projection and emits compact
// manifest events in one transaction. Removals occur only after a complete
// source scan so a missing manifest cannot be mistaken for a deletion. It is
// used by tests and the initial projection seed.
func (d *Database) SyncImportedManifests(values map[string]ImportedManifest, scanComplete bool) (ManifestSyncResult, error) {
	result := ManifestSyncResult{Warnings: []string{}}
	err := d.db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(bucketMeta)
		events := tx.Bucket(bucketEvents)
		revisions := tx.Bucket(bucketRevisions)
		sources := tx.Bucket(bucketImportSources)
		projection, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(ManifestProjection))
		if err != nil {
			return err
		}
		sequence := decodeUint64(meta.Get(keyGlobalSequence))
		ids := make([]string, 0, len(values))
		for id := range values {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			value := values[id]
			if string(sources.Get([]byte(id))) == value.Digest && projection.Get([]byte(id)) != nil {
				result.Unchanged++
				continue
			}
			encoded, err := json.Marshal(value.Manifest)
			if err != nil {
				return fmt.Errorf("encode imported manifest %s: %w", id, err)
			}
			sequence++
			revision := decodeUint64(revisions.Get([]byte(id))) + 1
			if err := revisions.Put([]byte(id), encodeUint64(revision)); err != nil {
				return err
			}
			event := importedManifestEvent(sequence, revision, id, "manifest.imported", value.Digest)
			eventBytes, err := json.Marshal(event)
			if err != nil {
				return err
			}
			if err := events.Put(encodeUint64(sequence), eventBytes); err != nil {
				return err
			}
			if err := tx.Bucket(bucketEventIDs).Put([]byte(event.ID), encodeUint64(sequence)); err != nil {
				return err
			}
			if err := projection.Put([]byte(id), encoded); err != nil {
				return err
			}
			if err := sources.Put([]byte(id), []byte(value.Digest)); err != nil {
				return err
			}
			result.Imported++
		}
		if scanComplete {
			stale := []string{}
			if err := sources.ForEach(func(key, _ []byte) error {
				if _, ok := values[string(key)]; !ok {
					stale = append(stale, string(key))
				}
				return nil
			}); err != nil {
				return err
			}
			sort.Strings(stale)
			for _, id := range stale {
				sequence++
				revision := decodeUint64(revisions.Get([]byte(id))) + 1
				if err := revisions.Put([]byte(id), encodeUint64(revision)); err != nil {
					return err
				}
				event := importedManifestEvent(sequence, revision, id, "manifest.removed", string(sources.Get([]byte(id))))
				eventBytes, err := json.Marshal(event)
				if err != nil {
					return err
				}
				if err := events.Put(encodeUint64(sequence), eventBytes); err != nil {
					return err
				}
				if err := tx.Bucket(bucketEventIDs).Put([]byte(event.ID), encodeUint64(sequence)); err != nil {
					return err
				}
				if err := projection.Delete([]byte(id)); err != nil {
					return err
				}
				if err := sources.Delete([]byte(id)); err != nil {
					return err
				}
				result.Removed++
			}
		}
		if err := meta.Put(keyGlobalSequence, encodeUint64(sequence)); err != nil {
			return err
		}
		result.GlobalSequence = sequence
		return nil
	})
	if err == nil && (result.Imported > 0 || result.Removed > 0) {
		d.changes.recordAll()
	}
	return result, err
}

func importedManifestEvent(sequence, revision uint64, itemID, eventType, digest string) DomainEvent {
	identity := fmt.Sprintf("%s:%s:%d:%s", eventType, itemID, revision, digest)
	sum := sha256.Sum256([]byte(identity))
	id := "seed-" + hex.EncodeToString(sum[:16])
	payload, _ := json.Marshal(map[string]string{"source": "manifest", "digest": digest})
	return DomainEvent{Sequence: sequence, ID: id, ItemID: itemID, ItemRevision: revision, Type: eventType, Timestamp: time.Now().UTC(), Actor: "wi", CausationID: id, Payload: payload}
}

// ListItemEvents returns every compact domain event for one work item in
// commit order. Callers that need public model.Event values convert via
// DomainEvent.toModelEvent.
func (d *Database) ListItemEvents(itemID string) ([]DomainEvent, error) {
	if !model.ValidID(itemID) {
		return nil, fmt.Errorf("invalid work item id %q", itemID)
	}
	events := []DomainEvent{}
	err := d.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketEvents).ForEach(func(_, value []byte) error {
			// Most events are other items'; decoding costs more than reading.
			if !bytes.Contains(value, []byte(itemID)) {
				return nil
			}
			var event DomainEvent
			if err := json.Unmarshal(value, &event); err != nil {
				return err
			}
			if event.ItemID == itemID {
				events = append(events, event)
			}
			return nil
		})
	})
	return events, err
}

func (d *Database) ListProjection(projection string) (map[string]json.RawMessage, error) {
	if projection == "" {
		return nil, errors.New("projection is required")
	}
	values := map[string]json.RawMessage{}
	err := d.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketProjections).Bucket([]byte(projection))
		if bucket == nil {
			return nil
		}
		return bucket.ForEach(func(key, value []byte) error {
			if value != nil {
				values[string(key)] = append(json.RawMessage(nil), value...)
			}
			return nil
		})
	})
	return values, err
}

func (d *Database) ReadProjection(projection, key string, target any) (bool, error) {
	if projection == "" || key == "" {
		return false, errors.New("projection and key are required")
	}
	var value []byte
	err := d.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketProjections).Bucket([]byte(projection))
		if bucket == nil {
			return nil
		}
		if stored := bucket.Get([]byte(key)); stored != nil {
			value = append([]byte(nil), stored...)
		}
		return nil
	})
	if err != nil || value == nil {
		return false, err
	}
	if err := json.Unmarshal(value, target); err != nil {
		return false, err
	}
	return true, nil
}

// errDuplicateEvent refuses an event whose ID is already in the history.
var errDuplicateEvent = errors.New("duplicate event id")

// recordedEventTx reads an event of the history by its ID.
func recordedEventTx(tx *bolt.Tx, eventID string) (DomainEvent, bool, error) {
	sequence := tx.Bucket(bucketEventIDs).Get([]byte(eventID))
	if sequence == nil {
		return DomainEvent{}, false, nil
	}
	var event DomainEvent
	if err := json.Unmarshal(tx.Bucket(bucketEvents).Get(sequence), &event); err != nil {
		return DomainEvent{}, false, fmt.Errorf("read recorded event %s: %w", eventID, err)
	}
	return event, true, nil
}

func encodeUint64(value uint64) []byte {
	encoded := make([]byte, 8)
	binary.BigEndian.PutUint64(encoded, value)
	return encoded
}

func decodeUint64(value []byte) uint64 {
	if len(value) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(value)
}

// appendDomainEventTx appends one compact event with the next global
// sequence, refusing an event identity already recorded.
func appendDomainEventTx(tx *bolt.Tx, event DomainEvent) (uint64, error) {
	sequence := decodeUint64(tx.Bucket(bucketMeta).Get(keyGlobalSequence))
	if sequence == ^uint64(0) {
		return 0, fmt.Errorf("global event sequence exhausted")
	}
	sequence++
	event.Sequence = sequence
	if tx.Bucket(bucketEventIDs).Get([]byte(event.ID)) != nil {
		return 0, fmt.Errorf("event identity already exists")
	}
	data, err := json.Marshal(event)
	if err != nil {
		return 0, err
	}
	if err := tx.Bucket(bucketEvents).Put(encodeUint64(sequence), data); err != nil {
		return 0, err
	}
	if err := tx.Bucket(bucketEventIDs).Put([]byte(event.ID), encodeUint64(sequence)); err != nil {
		return 0, err
	}
	return sequence, tx.Bucket(bucketMeta).Put(keyGlobalSequence, encodeUint64(sequence))
}
