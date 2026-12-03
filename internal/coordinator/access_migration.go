package coordinator

import (
	"encoding/json"
	"fmt"

	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

func accessEntryID(subject string, target model.AccessTarget) string {
	// Keep existing item-entry IDs stable across migration and replacement.
	on := target.String()
	if target.Kind == model.AccessTargetItem {
		on = target.ID
	}
	if target.Kind == model.AccessTargetEveryItem {
		on = model.EveryItem
		if target.RepositoryID != "" {
			on = model.EveryItem + ":" + target.RepositoryID
		}
	}
	return subject + ":" + on
}

// upgradeSchema8To9 converts numeric legacy levels and item-only targets in one
// transaction. A malformed record refuses open rather than silently granting it.
func upgradeSchema8To9(tx *bolt.Tx) error {
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(AccessProjection))
	if bucket != nil {
		changes := map[string]model.AccessEntry{}
		if err := bucket.ForEach(func(k, v []byte) error {
			var raw struct {
				model.AccessEntry
				ItemID string `json:"item_id"`
			}
			if err := json.Unmarshal(v, &raw); err != nil {
				return fmt.Errorf("access entry %s: %w", k, err)
			}
			entry := raw.AccessEntry
			if entry.Target.Kind == "" {
				if raw.ItemID == model.EveryItem {
					entry.Target = model.AccessTarget{Kind: model.AccessTargetEveryItem}
				} else {
					entry.Target = model.AccessTarget{Kind: model.AccessTargetItem, ID: raw.ItemID}
				}
				switch entry.Level {
				case 1:
					entry.Level = model.AccessView
				case 2:
					entry.Level = model.AccessMessage
				case 3, 4:
					entry.Level = model.AccessControl
				case 5:
					entry.Level = model.AccessManage
				default:
					return fmt.Errorf("access entry %s: invalid legacy level %d", k, entry.Level)
				}
			} else if raw.ItemID != "" {
				return fmt.Errorf("access entry %s has both legacy and typed targets", k)
			}
			if err := entry.Validate(); err != nil {
				return fmt.Errorf("access entry %s: %w", k, err)
			}
			changes[string(k)] = entry
			return nil
		}); err != nil {
			return err
		}
		for k, entry := range changes {
			if err := putProjectionValue(tx, AccessProjection, k, entry); err != nil {
				return err
			}
		}
	}
	return removeIntegrationBranchDefaults(tx)
}

// removeIntegrationBranchDefaults deletes the entries wi itself created in
// step 1, letting every item's agent write on each integration branch: agents
// now request merges and their owners merge. An entry a person granted is
// theirs, and stays.
func removeIntegrationBranchDefaults(tx *bolt.Tx) error {
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(AccessProjection))
	if bucket == nil {
		return nil
	}
	var stale [][]byte
	if err := bucket.ForEach(func(k, v []byte) error {
		var entry model.AccessEntry
		if json.Unmarshal(v, &entry) != nil {
			return nil
		}
		if entry.GrantedBy == model.SystemActor && entry.Subject == model.EveryItemPrincipal && entry.Target.Kind == model.AccessTargetBranch && entry.Level == model.AccessWrite {
			stale = append(stale, append([]byte(nil), k...))
		}
		return nil
	}); err != nil {
		return err
	}
	for _, k := range stale {
		if err := bucket.Delete(k); err != nil {
			return err
		}
	}
	return nil
}
