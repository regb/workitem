package coordinator

import (
	"slices"
	"time"

	bolt "go.etcd.io/bbolt"
)

// LastPromptAt is the last new request to the agent, from an accepted API
// message or a native user message. It does not measure activity in a turn.
func (d *Database) LastPromptAt(itemID string) (*time.Time, error) {
	var at *time.Time
	err := d.db.View(func(tx *bolt.Tx) error {
		var err error
		at, err = lastPromptAtTx(tx, itemID)
		return err
	})
	return at, err
}

func lastPromptAtTx(tx *bolt.Tx, itemID string) (*time.Time, error) {
	activity, _, err := readAttentionActivityTx(tx, itemID)
	if err != nil {
		return nil, err
	}
	api, native := activity.LastAPIPromptAt, activity.LastRequestedAt
	if activity.LastNativePromptID == "" || native == nil || api != nil && !native.After(*api) {
		return laterTime(api, native), nil
	}
	// A native record linked to an API message is the same request, even
	// when the driver writes it with a later timestamp. Resolve the link
	// here, since prompt.saved and native indexing can arrive in either order.
	var links promptLinks
	if _, err := readProjectionTx(tx, PromptLinksProjection, itemID, &links); err != nil {
		return nil, err
	}
	for i := len(links.Links) - 1; i >= 0; i-- {
		link := links.Links[i]
		if !slices.Contains(link.NativeIDs, activity.LastNativePromptID) {
			continue
		}
		var receipt APIMessageReceipt
		found, err := readProjectionTx(tx, apiMessagesProjection, apiMessageKey(itemID, link.RequestID), &receipt)
		if err != nil {
			return nil, err
		}
		if found {
			if receipt.BlockerFollowUp {
				return api, nil
			}
			return laterTime(api, &receipt.CreatedAt), nil
		}
		break
	}
	return laterTime(api, native), nil
}
