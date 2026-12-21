package coordinator

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

// apiMessagesProjection keeps the receipts of the messages sent through the
// API, keyed by item ID, a zero byte and the message ID: an item's receipts
// are one prefix scan, and no reader looks at another item's.
const apiMessagesProjection = "api_messages"

// apiMessageEnvelopesProjection keeps, keyed like receipts by item ID, a zero
// byte and the envelope's marker, who sent each message that reached an
// item's agent wrapped. History names its sender for as long as the
// conversation shows it, so an envelope outlives its receipt, until the
// item is deleted.
const apiMessageEnvelopesProjection = "api_message_envelopes"

// legacyAPIMessagesProjection held receipts keyed by a hash of the item and
// message IDs, which no reader could find by item. Opening the database
// moves them to apiMessagesProjection.
const legacyAPIMessagesProjection = "api_message_receipts"

// Receipts are pruned per item as messages arrive, and when the item
// closes. A receipt serves retries of its send and the delivery state they
// report, which matter briefly; the latest also answers who the item heard
// from last. An item keeps its latest receipt, its undelivered ones for
// undeliveredAPIMessageAge, and its delivered ones for
// deliveredAPIMessageAge, at most maxDeliveredAPIMessages of them. Ages
// count back from the item's latest receipt, not the clock, so an idle
// item keeps what it had.
const (
	maxDeliveredAPIMessages  = 100
	deliveredAPIMessageAge   = 7 * 24 * time.Hour
	undeliveredAPIMessageAge = 30 * 24 * time.Hour
)

// APIMessageReceipt records the external handoff, not native conversation text.
// A pending handoff is retried only with the same deterministic command ID on
// the same runtime; it must never be replayed onto a replacement runtime.
type APIMessageReceipt struct {
	ItemID     string `json:"item_id"`
	MessageID  string `json:"message_id"`
	RuntimeID  string `json:"runtime_id"`
	Generation uint32 `json:"generation"`
	// Accepted is the driver's handoff acknowledgement, including queued work.
	// It must not be mistaken for native submission of a Claude follow-up.
	Accepted  bool      `json:"accepted,omitempty"`
	Delivered bool      `json:"delivered"`
	CreatedAt time.Time `json:"created_at"`
	// Sender is who sent it, as the daemon verified: a user, or another
	// item's agent.
	Sender string `json:"sender,omitempty"`
	// Marker is the envelope's, when the message reached the agent wrapped.
	Marker string `json:"marker,omitempty"`
	// AwaitsReply says the sender waits for the reply, so it needs no
	// notice of the turn's end.
	AwaitsReply bool `json:"awaits_reply,omitempty"`
	// A blocker follow-up does not supersede other follow-ups.
	BlockerFollowUp bool `json:"blocker_follow_up,omitempty"`
}

// APIMessageEnvelope is who sent the message an envelope wrapped.
type APIMessageEnvelope struct {
	MessageID string    `json:"message_id"`
	Sender    string    `json:"sender"`
	Marker    string    `json:"marker"`
	CreatedAt time.Time `json:"created_at"`
}

// itemKeyPrefix is the prefix of an item's keys in the receipt and envelope
// projections. Item IDs hold no zero byte.
func itemKeyPrefix(itemID string) []byte { return []byte(itemID + "\x00") }

func apiMessageKey(itemID, messageID string) []byte {
	return []byte(itemID + "\x00" + messageID)
}

func (d *Database) APIMessage(itemID, messageID string) (APIMessageReceipt, bool, error) {
	var value APIMessageReceipt
	found := false
	err := d.db.View(func(tx *bolt.Tx) error {
		var err error
		value, found, err = readAPIMessageTx(tx, itemID, messageID)
		return err
	})
	return value, found, err
}

func readAPIMessageTx(tx *bolt.Tx, itemID, messageID string) (APIMessageReceipt, bool, error) {
	var value APIMessageReceipt
	if itemID == "" || strings.Contains(itemID, "\x00") {
		return value, false, nil
	}
	found, err := readProjectionTx(tx, apiMessagesProjection, string(apiMessageKey(itemID, messageID)), &value)
	return value, found, err
}

func (d *Database) RecordAPIMessage(value APIMessageReceipt) error {
	if value.ItemID == "" || strings.Contains(value.ItemID, "\x00") {
		return apperr.Invalidf("message receipt requires an item ID")
	}
	return d.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(apiMessagesProjection))
		if err != nil {
			return err
		}
		key := apiMessageKey(value.ItemID, value.MessageID)
		raw := bucket.Get(key)
		if raw != nil {
			var old APIMessageReceipt
			if err := json.Unmarshal(raw, &old); err != nil {
				return err
			}
			if old.RuntimeID != value.RuntimeID || old.Generation != value.Generation {
				return apperr.Stalef("message was reserved on another agent generation")
			}
			if old.Delivered {
				return nil
			}
			value.CreatedAt, value.BlockerFollowUp = old.CreatedAt, old.BlockerFollowUp
			value.Accepted = value.Accepted || old.Accepted
			if value.Marker == "" {
				value.Sender, value.Marker = old.Sender, old.Marker
			}
		}
		if err := putAPIMessageTx(tx, value); err != nil {
			return err
		}
		if raw == nil {
			// Only a new receipt adds to what the item keeps.
			if err := pruneAPIMessagesTx(tx, value.ItemID, false); err != nil {
				return err
			}
		}
		if (!value.Accepted && !value.Delivered) || value.BlockerFollowUp || !model.ValidID(value.ItemID) {
			return nil
		}
		activity, _, err := readAttentionActivityTx(tx, value.ItemID)
		if err != nil {
			return err
		}
		at := value.CreatedAt.UTC()
		if activity.LastAPIPromptAt != nil && !at.After(*activity.LastAPIPromptAt) {
			return nil
		}
		activity.LastAPIPromptAt = &at
		return putAttentionActivityTx(tx, activity)
	})
}

// putAPIMessageTx stores a receipt and the envelope it names.
func putAPIMessageTx(tx *bolt.Tx, value APIMessageReceipt) error {
	if err := putRawProjectionTx(tx, apiMessagesProjection, apiMessageKey(value.ItemID, value.MessageID), value); err != nil {
		return err
	}
	if value.Marker == "" {
		return nil
	}
	envelope := APIMessageEnvelope{MessageID: value.MessageID, Sender: value.Sender, Marker: value.Marker, CreatedAt: value.CreatedAt}
	return putRawProjectionTx(tx, apiMessageEnvelopesProjection, apiMessageKey(value.ItemID, value.Marker), envelope)
}

func putRawProjectionTx(tx *bolt.Tx, projection string, key []byte, value any) error {
	bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(projection))
	if err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return bucket.Put(key, data)
}

// ForgetAPIMessage removes the receipt of a send the agent refused, and its
// envelope: the agent never saw it.
func (d *Database) ForgetAPIMessage(itemID, messageID string) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketProjections).Bucket([]byte(apiMessagesProjection))
		if bucket == nil {
			return nil
		}
		key := apiMessageKey(itemID, messageID)
		var old APIMessageReceipt
		if raw := bucket.Get(key); raw != nil && json.Unmarshal(raw, &old) == nil && old.Marker != "" {
			if envelopes := tx.Bucket(bucketProjections).Bucket([]byte(apiMessageEnvelopesProjection)); envelopes != nil {
				if err := envelopes.Delete(apiMessageKey(itemID, old.Marker)); err != nil {
					return err
				}
			}
		}
		return bucket.Delete(key)
	})
}

// LatestAPIMessage is the last message sent to an item through the API.
func (d *Database) LatestAPIMessage(itemID string) (APIMessageReceipt, bool, error) {
	var latest APIMessageReceipt
	found := false
	err := d.db.View(func(tx *bolt.Tx) error {
		receipts, err := itemAPIMessagesTx(tx, itemID)
		if err != nil {
			return err
		}
		for _, value := range receipts {
			if !found || value.CreatedAt.After(latest.CreatedAt) {
				latest, found = value, true
			}
		}
		return nil
	})
	return latest, found, err
}

// APIMessageByEnvelope is the envelope of the message that reached an item's
// agent wrapped with marker: a history entry that shows the marker was that
// message, even when its delivery was never linked to the entry, or its
// receipt is gone.
func (d *Database) APIMessageByEnvelope(itemID, marker string) (APIMessageEnvelope, bool, error) {
	var value APIMessageEnvelope
	if itemID == "" || marker == "" || strings.Contains(itemID, "\x00") {
		return value, false, nil
	}
	found, err := d.ReadProjection(apiMessageEnvelopesProjection, string(apiMessageKey(itemID, marker)), &value)
	return value, found, err
}

// itemAPIMessagesTx lists an item's receipts, and only its.
func itemAPIMessagesTx(tx *bolt.Tx, itemID string) ([]APIMessageReceipt, error) {
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(apiMessagesProjection))
	if bucket == nil || itemID == "" || strings.Contains(itemID, "\x00") {
		return nil, nil
	}
	var out []APIMessageReceipt
	prefix := itemKeyPrefix(itemID)
	cursor := bucket.Cursor()
	for key, raw := cursor.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, raw = cursor.Next() {
		var value APIMessageReceipt
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}

// pruneAPIMessagesTx removes an item's receipts that no longer serve a
// purpose. A closed item keeps no delivered receipt but its latest: no
// message reaches it, and none is retried until it is reopened. Envelopes
// stay.
func pruneAPIMessagesTx(tx *bolt.Tx, itemID string, closed bool) error {
	receipts, err := itemAPIMessagesTx(tx, itemID)
	if err != nil || len(receipts) < 2 {
		return err
	}
	// Newest first; ties by message ID, so pruning is deterministic.
	slices.SortFunc(receipts, func(a, b APIMessageReceipt) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.MessageID, a.MessageID)
	})
	newest := receipts[0].CreatedAt
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(apiMessagesProjection))
	delivered := 0
	for _, value := range receipts[1:] {
		age := newest.Sub(value.CreatedAt)
		keep := false
		if value.Delivered {
			delivered++
			keep = !closed && delivered < maxDeliveredAPIMessages && age <= deliveredAPIMessageAge
		} else {
			keep = age <= undeliveredAPIMessageAge
		}
		if !keep {
			if err := bucket.Delete(apiMessageKey(itemID, value.MessageID)); err != nil {
				return err
			}
		}
	}
	return nil
}

// deleteItemAPIMessagesTx removes a deleted item's receipts and envelopes.
func deleteItemAPIMessagesTx(tx *bolt.Tx, itemID string) error {
	if itemID == "" || strings.Contains(itemID, "\x00") {
		return nil
	}
	prefix := itemKeyPrefix(itemID)
	for _, name := range []string{apiMessagesProjection, apiMessageEnvelopesProjection} {
		bucket := tx.Bucket(bucketProjections).Bucket([]byte(name))
		if bucket == nil {
			continue
		}
		var keys [][]byte
		cursor := bucket.Cursor()
		for key, _ := cursor.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, _ = cursor.Next() {
			keys = append(keys, append([]byte(nil), key...))
		}
		for _, key := range keys {
			if err := bucket.Delete(key); err != nil {
				return err
			}
		}
	}
	return nil
}

// migrateAPIMessagesTx moves receipts from their former hashed keys to
// item-scoped ones, with their envelopes, and prunes each item's. Receipts
// are a projection: one that no longer decodes, or names no item, serves no
// reader and is dropped. The move is one transaction, and a database
// without the former projection is left as it is.
func migrateAPIMessagesTx(tx *bolt.Tx) error {
	projections := tx.Bucket(bucketProjections)
	legacy := projections.Bucket([]byte(legacyAPIMessagesProjection))
	if legacy == nil {
		return nil
	}
	items := map[string]bool{}
	err := legacy.ForEach(func(_, raw []byte) error {
		var value APIMessageReceipt
		if raw == nil || json.Unmarshal(raw, &value) != nil || value.ItemID == "" || strings.Contains(value.ItemID, "\x00") {
			return nil
		}
		items[value.ItemID] = true
		return putAPIMessageTx(tx, value)
	})
	if err != nil {
		return err
	}
	if err := projections.DeleteBucket([]byte(legacyAPIMessagesProjection)); err != nil {
		return err
	}
	manifests := projections.Bucket([]byte(ManifestProjection))
	for itemID := range items {
		var manifest model.Manifest
		closed := manifests != nil && json.Unmarshal(manifests.Get([]byte(itemID)), &manifest) == nil && manifest.State == model.StateClosed
		if err := pruneAPIMessagesTx(tx, itemID, closed); err != nil {
			return err
		}
	}
	return nil
}
