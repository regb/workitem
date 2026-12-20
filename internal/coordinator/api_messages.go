package coordinator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

const apiMessagesProjection = "api_message_receipts"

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

func apiMessageKey(itemID, messageID string) string {
	sum := sha256.Sum256([]byte(itemID + "\x00" + messageID))
	return hex.EncodeToString(sum[:])
}
func (d *Database) APIMessage(itemID, messageID string) (APIMessageReceipt, bool, error) {
	var value APIMessageReceipt
	found, err := d.ReadProjection(apiMessagesProjection, apiMessageKey(itemID, messageID), &value)
	return value, found, err
}
func (d *Database) RecordAPIMessage(value APIMessageReceipt) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(apiMessagesProjection))
		if err != nil {
			return err
		}
		key := []byte(apiMessageKey(value.ItemID, value.MessageID))
		if raw := bucket.Get(key); raw != nil {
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
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		if err := bucket.Put(key, data); err != nil {
			return err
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
func (d *Database) ForgetAPIMessage(itemID, messageID string) error {
	return d.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketProjections).Bucket([]byte(apiMessagesProjection))
		if bucket == nil {
			return nil
		}
		return bucket.Delete([]byte(apiMessageKey(itemID, messageID)))
	})
}

// LatestAPIMessage is the last message sent to an item through the API.
func (d *Database) LatestAPIMessage(itemID string) (APIMessageReceipt, bool, error) {
	raw, err := d.ListProjection(apiMessagesProjection)
	if err != nil {
		return APIMessageReceipt{}, false, err
	}
	var latest APIMessageReceipt
	found := false
	for _, data := range raw {
		var value APIMessageReceipt
		if err := json.Unmarshal(data, &value); err != nil {
			return APIMessageReceipt{}, false, err
		}
		if value.ItemID == itemID && (!found || value.CreatedAt.After(latest.CreatedAt)) {
			latest, found = value, true
		}
	}
	return latest, found, nil
}

// EnvelopedAPIMessages are the receipts of the messages that reached an
// item's agent in an envelope, by the envelope's marker: a history entry
// that shows a marker was that message, even when its delivery was never
// linked to the entry.
func (d *Database) EnvelopedAPIMessages(itemID string) (map[string]APIMessageReceipt, error) {
	raw, err := d.ListProjection(apiMessagesProjection)
	if err != nil {
		return nil, err
	}
	out := map[string]APIMessageReceipt{}
	for _, data := range raw {
		var value APIMessageReceipt
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
		if value.ItemID == itemID && value.Marker != "" {
			out[value.Marker] = value
		}
	}
	return out, nil
}
