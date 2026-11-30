package coordinator

import (
	"encoding/json"
	"fmt"
	"time"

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
	repos := tx.Bucket(bucketProjections).Bucket([]byte(RepositoryProjection))
	if repos == nil {
		return nil
	}
	return repos.ForEach(func(_, v []byte) error {
		var repo model.OwnedRepository
		if err := json.Unmarshal(v, &repo); err != nil {
			return err
		}
		return seedIntegrationBranchAccess(tx, repo)
	})
}

// Step 1 preserves self-merging repositories with an ordinary, revocable entry.
// Step 3 removes this default when merge requests become the normal workflow.
func seedIntegrationBranchAccess(tx *bolt.Tx, repo model.OwnedRepository) error {
	target := model.AccessTarget{Kind: model.AccessTargetBranch, ID: repo.IntegrationBranch, RepositoryID: repo.ID}
	entry := model.AccessEntry{ID: accessEntryID(model.EveryItemPrincipal, target), Subject: model.EveryItemPrincipal, Target: target, Level: model.AccessWrite, GrantedBy: model.SystemActor, GrantedAt: time.Now().UTC()}
	if err := entry.Validate(); err != nil {
		return err
	}
	if b := tx.Bucket(bucketProjections).Bucket([]byte(AccessProjection)); b != nil && b.Get([]byte(entry.ID)) != nil {
		return nil
	}
	return putProjectionValue(tx, AccessProjection, entry.ID, entry)
}
