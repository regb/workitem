package coordinator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/apperr"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/store"
	bolt "go.etcd.io/bbolt"
)

const (
	RuntimeOwnershipProjection  = "runtime_ownership"
	TerminalOwnershipProjection = "terminal_ownership"
	StoreManifestSave           = "manifest.save"
	StoreEventAppend            = "event.append"
	StoreTerminalRuntimeSave    = "terminal_runtime.save"
	StoreTerminalRuntimeRemove  = "terminal_runtime.remove"
	StoreAgentRuntimeSave       = "agent_runtime.save"
	StoreItemDelete             = "item.delete"
)

type StoreCommand struct {
	ID               string    `json:"id"`
	ProtocolVersion  int       `json:"protocol_version"`
	Operation        string    `json:"operation"`
	ItemID           string    `json:"item_id"`
	ExpectedRevision *uint64   `json:"expected_revision"`
	PayloadDigest    string    `json:"payload_digest"`
	CreatedAt        time.Time `json:"created_at"`
}

type StoreCommandRequest struct {
	Command StoreCommand    `json:"command"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type StoreCommandResult struct {
	CommandID   string      `json:"command_id"`
	Revision    uint64      `json:"revision"`
	Event       DomainEvent `json:"event"`
	Duplicate   bool        `json:"duplicate,omitempty"`
	CommittedAt time.Time   `json:"committed_at"`
}

type storeCommandOutcome struct {
	Command StoreCommand       `json:"store_command"`
	Result  StoreCommandResult `json:"store_result"`
}

func StorePayloadDigest(payload []byte) string {
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}

func (d *Database) ExecuteStoreCommand(command StoreCommand, payload json.RawMessage) (StoreCommandResult, error) {
	if command.ID == "" || compactIdentifier(command.ID, 200) != command.ID || !model.ValidID(command.ItemID) || command.ExpectedRevision == nil {
		return StoreCommandResult{}, errors.New("valid command id, item id, and expected revision are required")
	}
	if command.ProtocolVersion != ProtocolVersion {
		return StoreCommandResult{}, fmt.Errorf("unsupported command protocol %d", command.ProtocolVersion)
	}
	if StorePayloadDigest(payload) != command.PayloadDigest {
		return StoreCommandResult{}, errors.New("store command payload digest mismatch")
	}
	if command.CreatedAt.IsZero() {
		command.CreatedAt = time.Now().UTC()
	}
	var result StoreCommandResult
	err := d.db.Update(func(tx *bolt.Tx) error {
		outcomes := tx.Bucket(bucketDomainCommands)
		if encoded := outcomes.Get([]byte(command.ID)); encoded != nil {
			var outcome storeCommandOutcome
			if err := json.Unmarshal(encoded, &outcome); err != nil {
				return err
			}
			if outcome.Command.ID == "" || !sameStoreCommand(outcome.Command, command) {
				return fmt.Errorf("command id %s was already used with different input", command.ID)
			}
			result = outcome.Result
			result.Duplicate = true
			return nil
		}
		if err := receiptExpiredTx(tx, command.ID); err != nil {
			return err
		}
		projection := tx.Bucket(bucketProjections).Bucket([]byte(ManifestProjection))
		if projection == nil || projection.Get([]byte(command.ItemID)) == nil {
			return store.ErrNotFound
		}
		revisions := tx.Bucket(bucketRevisions)
		revision := decodeUint64(revisions.Get([]byte(command.ItemID)))
		if revision != *command.ExpectedRevision {
			return apperr.Stalef("item revision conflict: expected %d, current %d", *command.ExpectedRevision, revision)
		}
		eventType, compactPayload, err := d.applyCanonicalStoreMutation(tx, command, payload)
		if err != nil {
			return err
		}
		eventTimestamp := command.CreatedAt.UTC()
		origin := model.Origin{Actor: model.SystemActor}
		if command.Operation == StoreEventAppend {
			var appended model.Event
			if json.Unmarshal(payload, &appended) == nil {
				if !appended.Time.IsZero() {
					eventTimestamp = appended.Time.UTC()
				}
				// An event names who did what it records.
				if recorded, err := commandOrigin(appended.Actor, appended.For, appended.Cause); err == nil && appended.Actor != "" {
					origin = recorded
				}
			}
		}
		sequence := decodeUint64(tx.Bucket(bucketMeta).Get(keyGlobalSequence)) + 1
		revision++
		eventID := domainEventID(command.ID, 0)
		event := DomainEvent{Sequence: sequence, ID: eventID, ItemID: command.ItemID, ItemRevision: revision, Type: eventType, Timestamp: eventTimestamp, Actor: origin.Actor, For: origin.For, Cause: origin.Cause, CausationID: command.ID, Payload: compactPayload}
		encodedEvent, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if err := tx.Bucket(bucketEvents).Put(encodeUint64(sequence), encodedEvent); err != nil {
			return err
		}
		if err := tx.Bucket(bucketEventIDs).Put([]byte(eventID), encodeUint64(sequence)); err != nil {
			return err
		}
		if err := revisions.Put([]byte(command.ItemID), encodeUint64(revision)); err != nil {
			return err
		}
		if err := tx.Bucket(bucketMeta).Put(keyGlobalSequence, encodeUint64(sequence)); err != nil {
			return err
		}
		if requiresNativeWrite(command.Operation) {
			pending, err := json.Marshal(pendingNativeWrite{CommandID: command.ID, Sequence: sequence, Operation: command.Operation, Manifest: model.Manifest{ID: command.ItemID}})
			if err != nil {
				return err
			}
			if err := tx.Bucket(bucketPendingWrites).Put([]byte(command.ID), pending); err != nil {
				return err
			}
		}
		result = StoreCommandResult{CommandID: command.ID, Revision: revision, Event: event, CommittedAt: time.Now().UTC()}
		encodedOutcome, err := json.Marshal(storeCommandOutcome{Command: command, Result: result})
		if err != nil {
			return err
		}
		return outcomes.Put([]byte(command.ID), encodedOutcome)
	})
	if err == nil && !result.Duplicate {
		d.changes.record(command.ItemID)
	}
	return result, err
}

func (d *Database) applyCanonicalStoreMutation(tx *bolt.Tx, command StoreCommand, payload json.RawMessage) (string, json.RawMessage, error) {
	compact, _ := json.Marshal(map[string]any{"operation": command.Operation, "payload_digest": command.PayloadDigest})
	projection := tx.Bucket(bucketProjections).Bucket([]byte(ManifestProjection))
	switch command.Operation {
	case StoreManifestSave:
		var manifest model.Manifest
		if err := json.Unmarshal(payload, &manifest); err != nil {
			return "", nil, err
		}
		normalized, err := store.NormalizeManifest(manifest)
		if err != nil {
			return "", nil, err
		}
		var previous model.Manifest
		if err := json.Unmarshal(projection.Get([]byte(command.ItemID)), &previous); err != nil {
			return "", nil, err
		}
		oldBlockers, _ := json.Marshal(previous.Blockers)
		newBlockers, _ := json.Marshal(normalized.Blockers)
		if (len(previous.Blockers) > 0 || len(normalized.Blockers) > 0) && string(oldBlockers) != string(newBlockers) {
			return "", nil, errors.New("blocker changes require a typed manifest command")
		}
		// Follow-ups belong to blocker commands; a whole-manifest save keeps
		// the stored ones, however old the caller's copy.
		normalized.FollowUps = previous.FollowUps
		// A closing item keeps the slug it had, to still be named by it.
		if normalized.State == model.StateClosed {
			normalized.ClosedSlug = previous.ClosedSlug
			if previous.State != model.StateClosed && previous.Slug != "" {
				normalized.ClosedSlug = previous.Slug
			}
			if previous.State != model.StateClosed {
				if err := pruneAPIMessagesTx(tx, command.ItemID, true); err != nil {
					return "", nil, err
				}
			}
		}
		if err := validateRepositoryReference(tx, normalized); err != nil {
			return "", nil, err
		}
		if previous.Repository.ID != "" && (previous.Repository.ID != normalized.Repository.ID || previous.Repository.CreatedFromCommit != normalized.Repository.CreatedFromCommit) {
			return "", nil, errors.New("repository identity and created-from commit are immutable")
		}
		if !reflect.DeepEqual(previous.RenderRecord, normalized.RenderRecord) {
			return "", nil, errors.New("template render record is immutable")
		}
		if (previous.About == nil) != (normalized.About == nil) || previous.About != nil && *previous.About != *normalized.About {
			return "", nil, errors.New("about target and revision are immutable")
		}
		if previous.Checkout.Specification.Branch != normalized.Checkout.Specification.Branch {
			return "", nil, errors.New("implementation branch specification is immutable")
		}
		if previous.State != model.StateClosed && normalized.State != model.StateClosed && previous.Slug != normalized.Slug {
			return "", nil, errors.New("active slug is immutable; archive and restore to allocate a new slug")
		}
		if normalized.ID != command.ItemID {
			return "", nil, errors.New("manifest item id mismatch")
		}
		all, err := d.manifestsTx(tx, nil)
		if err != nil {
			return "", nil, err
		}
		if err := validateCanonicalCreateClaims(normalized, all); err != nil {
			return "", nil, err
		}
		if err := recordPlacementSourceTx(tx, normalized); err != nil {
			return "", nil, err
		}
		encoded, _ := json.Marshal(normalized)
		if err := projection.Put([]byte(command.ItemID), encoded); err != nil {
			return "", nil, err
		}
		digest := sha256.Sum256(encoded)
		if err := tx.Bucket(bucketImportSources).Put([]byte(command.ItemID), []byte(hex.EncodeToString(digest[:]))); err != nil {
			return "", nil, err
		}
		return "manifest.updated", compact, nil
	case StoreEventAppend:
		var event model.Event
		if err := json.Unmarshal(payload, &event); err != nil {
			return "", nil, err
		}
		typeName := compactIdentifier(event.Type, 128)
		if typeName == "" {
			return "", nil, errors.New("event type is required")
		}
		data := map[string]any{"event_type": typeName}
		if typeName == "work_item.start_refreshed" {
			// Keep bounded Git provenance in history, not just the event name.
			for _, key := range []string{"created_from_commit", "started_from_commit", "upstream"} {
				if value, ok := event.Data[key].(string); ok {
					data[key] = compactIdentifier(value, 256)
				}
			}
			if distance, ok := event.Data["distance"].(float64); ok && distance >= 0 {
				data["distance"] = distance
			}
		}
		if typeName == "message.withdrawn" {
			// Which message, and who had sent it; the actor is the event's.
			for _, key := range []string{"message_id", "sender"} {
				if value, ok := event.Data[key].(string); ok {
					data[key] = compactIdentifier(value, 256)
				}
			}
		}
		compact, _ = json.Marshal(data)
		if typeName == "attention.deferred" || typeName == "attention.read" || typeName == "attention.unread" {
			if err := recordAttentionMarkerTx(tx, command.ItemID, typeName, event.Time); err != nil {
				return "", nil, err
			}
		}
		return typeName, compact, nil
	case StoreAgentRuntimeSave:
		var runtime model.AgentRuntime
		if err := json.Unmarshal(payload, &runtime); err != nil {
			return "", nil, err
		}
		if runtime.WorkItemID != command.ItemID {
			return "", nil, errors.New("runtime item id mismatch")
		}
		// Bootstrap publishes capabilities concurrently with driver status facts.
		// A host snapshot must not roll back newer owner-fenced readiness.
		runtime.Generation = 1
		starts := true
		if bucket := tx.Bucket(bucketProjections).Bucket([]byte(RuntimeOwnershipProjection)); bucket != nil {
			var current model.AgentRuntime
			if data := bucket.Get([]byte(command.ItemID)); data != nil {
				if err := json.Unmarshal(data, &current); err != nil {
					return "", nil, err
				}
			}
			// The daemon records the process it launched from a record it read
			// before: its host may have started, and said more, since.
			if current.ID == runtime.ID && runtime.State == model.AgentRuntimeStarting && current.State != "" && current.State != model.AgentRuntimeStarting {
				runtime = current
			}
			if current.ID == runtime.ID && current.Generation != 0 {
				runtime.Generation = current.Generation
			} else if current.ID != runtime.ID {
				if current.Generation == ^uint32(0) {
					return "", nil, apperr.Exhaustedf("agent generation exhausted")
				}
				runtime.Generation = current.Generation + 1
			}
			starts = current.ID != runtime.ID
			// Only the driver reports setting values.
			if current.ID == runtime.ID {
				runtime.Settings = current.Settings
			}
			// The connection to its slot comes as events, not in a record that
			// was read before one.
			if current.ID == runtime.ID && runtime.StoppedAt == nil {
				runtime.Connection, runtime.ConnectionLostAt = current.Connection, current.ConnectionLostAt
			}
			if current.ID == runtime.ID && current.ReadinessObservedAt != nil && (runtime.ReadinessObservedAt == nil || !runtime.ReadinessObservedAt.After(*current.ReadinessObservedAt)) {
				runtime.Readiness = current.Readiness
				runtime.ReadinessReasonCode = current.ReadinessReasonCode
				runtime.ReadinessObservedAt = current.ReadinessObservedAt
			}
		}
		if err := putProjectionValue(tx, RuntimeOwnershipProjection, command.ItemID, runtime); err != nil {
			return "", nil, err
		}
		if starts {
			if err := recordUsageSpanTx(tx, runtime); err != nil {
				return "", nil, err
			}
		}
		return command.Operation, compact, nil
	case StoreTerminalRuntimeSave:
		var terminal model.TerminalRuntime
		if err := json.Unmarshal(payload, &terminal); err != nil {
			return "", nil, err
		}
		terminal.TmuxPanePath = ""
		if err := putProjectionValue(tx, TerminalOwnershipProjection, command.ItemID, terminal); err != nil {
			return "", nil, err
		}
		return command.Operation, compact, nil
	case StoreTerminalRuntimeRemove:
		if bucket := tx.Bucket(bucketProjections).Bucket([]byte(TerminalOwnershipProjection)); bucket != nil {
			_ = bucket.Delete([]byte(command.ItemID))
		}
		return command.Operation, compact, nil
	case StoreItemDelete:
		var manifest model.Manifest
		if err := json.Unmarshal(projection.Get([]byte(command.ItemID)), &manifest); err != nil {
			return "", nil, err
		}
		if manifest.State != model.StateClosed {
			return "", nil, fmt.Errorf("work item %s is %s; delete requires closed state", manifest.ID, manifest.State)
		}
		if err := projection.Delete([]byte(command.ItemID)); err != nil {
			return "", nil, err
		}
		if err := tx.Bucket(bucketImportSources).Delete([]byte(command.ItemID)); err != nil {
			return "", nil, err
		}
		if err := tx.Bucket(bucketReviewRecords).Delete([]byte(command.ItemID)); err != nil {
			return "", nil, err
		}
		for _, name := range []string{AgentObservationProjection, AttentionActivityProjection, RuntimeActivityProjection, ConversationProjection, RuntimeOwnershipProjection, TerminalOwnershipProjection, ItemCredentialProjection, PromptLinksProjection} {
			if bucket := tx.Bucket(bucketProjections).Bucket([]byte(name)); bucket != nil {
				_ = bucket.Delete([]byte(command.ItemID))
			}
		}
		if err := deleteItemUsageTx(tx, command.ItemID); err != nil {
			return "", nil, err
		}
		if err := deleteItemAPIMessagesTx(tx, command.ItemID); err != nil {
			return "", nil, err
		}
		return "work_item.deleted", compact, nil
	default:
		return "", nil, fmt.Errorf("unsupported store operation %q", command.Operation)
	}
}

func putProjectionValue(tx *bolt.Tx, projection, key string, value any) error {
	bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(projection))
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return bucket.Put([]byte(key), encoded)
}

func ptrTime(value time.Time) *time.Time { return &value }

func sameStoreCommand(left, right StoreCommand) bool {
	leftBytes, leftErr := json.Marshal(left)
	rightBytes, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && string(leftBytes) == string(rightBytes)
}

func mutationStagePath(database *Database, commandID string) string {
	digest := sha256.Sum256([]byte("mutation:" + commandID))
	return filepath.Join(filepath.Dir(database.path), ".coordinator-pending", hex.EncodeToString(digest[:])+".mutation")
}

func StageStoreMutation(database *Database, command StoreCommand, payload json.RawMessage) error {
	if len(payload) > MaxRequestBytes {
		return errors.New("store mutation payload is too large")
	}
	if StorePayloadDigest(payload) != command.PayloadDigest {
		return errors.New("store mutation payload digest mismatch")
	}
	path := mutationStagePath(database, command.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".mutation-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = tmp.Close(); _ = os.Remove(name) }()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(payload); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func RemoveStagedStoreMutation(database *Database, commandID string) {
	_ = os.Remove(mutationStagePath(database, commandID))
}

func requiresNativeWrite(operation string) bool {
	switch operation {
	case StoreItemDelete:
		return true
	default:
		return false
	}
}
