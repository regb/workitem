package git

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// An export's objects are the item's own work and stay in the store once
// accepted. A slot can send the same large tree again and again, each time
// as a new pack, so accepted exports have a per-item byte budget: the packs
// accepted from an item's slots within a window may not exceed it. A refused
// export leaves nothing in the store, as any refused export does.

// MaxExportBytes is an item's budget of accepted export bytes per
// ExportBudgetWindow: four full-size exports.
var MaxExportBytes int64 = 4 * (512 << 20)

// ExportBudgetWindow is how long accepted exports count against the budget.
var ExportBudgetWindow = 24 * time.Hour

// ErrExportBudget refuses an export beyond its item's budget.
var ErrExportBudget = errors.New("export budget exhausted")

// exportUsage is an item's accepted export bytes since Start, recorded in
// the store beside its objects so that a daemon restart does not reset it.
type exportUsage struct {
	Start time.Time `json:"start"`
	Bytes int64     `json:"bytes"`
}

// exportBudgetLock serializes the check, acceptance and record of exports
// in this daemon. Acceptance only renames packs into place.
var exportBudgetLock sync.Mutex

// Item is the item whose refs these are.
func (r SlotRefs) Item() string {
	rest, ok := strings.CutPrefix(r.Prefix, "refs/wi/slot/")
	if !ok {
		return ""
	}
	item, _, _ := strings.Cut(rest, "/")
	return item
}

func exportUsagePath(store, item string) (string, error) {
	if item == "" || !filepath.IsLocal(item) || strings.ContainsAny(item, `/\.`) {
		return "", fmt.Errorf("invalid item for export budget: %q", item)
	}
	return filepath.Join(store, "wi", "export-usage", item+".json"), nil
}

// loadExportUsage reads an item's usage in the window that contains now. A
// missing record is no usage; a malformed one counts as a spent budget, so
// that damage to it does not lift the bound.
func loadExportUsage(path string, now time.Time) (exportUsage, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return exportUsage{Start: now}, nil
	}
	if err != nil {
		return exportUsage{}, err
	}
	var usage exportUsage
	if len(raw) > 4<<10 || json.Unmarshal(raw, &usage) != nil || usage.Bytes < 0 || usage.Start.After(now) {
		return exportUsage{Start: now, Bytes: MaxExportBytes}, nil
	}
	if now.Sub(usage.Start) >= ExportBudgetWindow {
		return exportUsage{Start: now}, nil
	}
	return usage, nil
}

func saveExportUsage(path string, usage exportUsage) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(usage)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".usage-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(raw); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

// quarantineBytes is the size of the packs an export brought.
func quarantineBytes(quarantine string) (int64, error) {
	entries, err := os.ReadDir(filepath.Join(quarantine, "pack"))
	if err != nil {
		return 0, err
	}
	var total int64
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return 0, err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	return total, nil
}

// acceptWithinBudget moves a checked quarantine into the store when the
// item's budget allows its packs, and records them against it.
func acceptWithinBudget(store, quarantine, objects string, refs SlotRefs, now time.Time) (int64, error) {
	path, err := exportUsagePath(store, refs.Item())
	if err != nil {
		return 0, err
	}
	size, err := quarantineBytes(quarantine)
	if err != nil {
		return 0, err
	}
	exportBudgetLock.Lock()
	defer exportBudgetLock.Unlock()
	usage, err := loadExportUsage(path, now)
	if err != nil {
		return 0, fmt.Errorf("read export budget: %w", err)
	}
	if usage.Bytes+size > MaxExportBytes {
		return 0, fmt.Errorf("%w: the item's exports since %s took %d bytes, this one %d, of %d per %s", ErrExportBudget, usage.Start.Format(time.RFC3339), usage.Bytes, size, MaxExportBytes, ExportBudgetWindow)
	}
	// Recorded first: a failure after it overcounts, never undercounts.
	usage.Bytes += size
	if err := saveExportUsage(path, usage); err != nil {
		return 0, fmt.Errorf("record export budget: %w", err)
	}
	if err := migrateQuarantine(quarantine, objects); err != nil {
		return 0, fmt.Errorf("accept export objects: %w", err)
	}
	return size, nil
}
