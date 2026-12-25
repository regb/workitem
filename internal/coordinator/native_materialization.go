package coordinator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/store"
)

// MaterializeNativeWrites applies the on-disk side effects of committed domain
// commands that own unrestricted native content: item directories and
// descriptions and deletion.
// Startup calls it before accepting work so an interrupted command finishes its
// native write rather than being lost.
func MaterializeNativeWrites(ctx context.Context, database *Database, native *store.Store) error {
	pending, err := database.PendingNativeWrites()
	if err != nil {
		return err
	}
	for _, write := range pending {
		started := time.Now()
		switch write.Operation {
		case "create":
			if err := materializeCreate(database, native, write); err != nil {
				return err
			}
			RemoveStagedDescription(database, write.CommandID)
		case "edit-description":
			if err := materializeDescriptionEdit(database, native, write); err != nil {
				// Keep the staged intent and let unrelated items remain usable.
				fmt.Fprintf(os.Stderr, "wi: pending description edit %s: %v\n", write.CommandID, err)
				continue
			}
			RemoveStagedDescription(database, write.CommandID)
		case StoreItemDelete:
			if err := native.RemoveItem(write.Manifest.ID); err != nil {
				return err
			}
			RemoveStagedStoreMutation(database, write.CommandID)
		case "":
			RemoveStagedStoreMutation(database, write.CommandID)
		default:
			return fmt.Errorf("unsupported pending native write operation %q; retain its staged content", write.Operation)
		}
		if err := database.ClearPendingNativeWrite(write.CommandID); err != nil {
			return err
		}
		if took := time.Since(started); database.slow.slow(took) {
			operation := write.Operation
			if operation == "" {
				operation = "store"
			}
			database.slow.note(took, "writing the files of a %s for %s took %s", operation, write.Manifest.ID, shownDuration(took))
		}
	}
	return nil
}

func materializeCreate(database *Database, native *store.Store, write pendingNativeWrite) error {
	itemDir := native.ItemDir(write.Manifest.ID)
	description, err := os.ReadFile(descriptionStagePath(database, write.CommandID))
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		description, err = os.ReadFile(filepath.Join(itemDir, model.DescriptionFilename))
		if err != nil {
			return fmt.Errorf("recover native description for %s: %w", write.Manifest.ID, err)
		}
	}
	if err := os.MkdirAll(itemDir, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(itemDir, "locks"), 0o700); err != nil {
		return err
	}
	descriptionPath := filepath.Join(itemDir, model.DescriptionFilename)
	if _, err := os.Lstat(descriptionPath); os.IsNotExist(err) {
		if err := os.WriteFile(descriptionPath, description, 0o600); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return nil
}
