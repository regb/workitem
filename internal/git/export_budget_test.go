package git

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A slot that exports the same large tree again and again sends it whole
// each time. The item's budget accepts it until the window's bytes would
// pass the bound, then refuses it, leaving the store as it was; another
// item's budget is its own; the window ending lifts the refusal.
func TestRepeatedExportsSpendTheItemsBudget(t *testing.T) {
	savedBytes, savedWindow := MaxExportBytes, ExportBudgetWindow
	t.Cleanup(func() { MaxExportBytes, ExportBudgetWindow = savedBytes, savedWindow })
	MaxExportBytes = 10 << 20
	f := newExchangeFixture(t)
	data := make([]byte, 4<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.slot, "large.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.slot, nil, "add", "large.bin")
	export := func(refs SlotRefs) (ExportedSnapshot, error) {
		// A new snapshot commit of the same tree each time.
		tree := runGit(t, f.slot, nil, "write-tree")
		head := runGit(t, f.slot, nil, "rev-parse", "HEAD")
		snapshot := runGit(t, f.slot, []byte(time.Now().String()), "commit-tree", tree, "-p", head)
		runGit(t, f.slot, nil, "update-ref", ExportSnapshotRef, snapshot)
		return New("git").FetchSlotExport(t.Context(), f.store, f.bundle(ExportSnapshotRef, "^"+f.main), refs)
	}
	var spent int64
	for i := 0; i < 2; i++ {
		got, err := export(f.refs)
		if err != nil {
			t.Fatalf("export %d: %v", i, err)
		}
		if got.Bytes < 4<<20 {
			t.Fatalf("export %d counted %d bytes", i, got.Bytes)
		}
		spent += got.Bytes
	}
	objects := f.storeObjects()
	if _, err := export(f.refs); !errors.Is(err, ErrExportBudget) {
		t.Fatalf("third export: %v", err)
	}
	if after := f.storeObjects(); after != objects {
		t.Fatalf("a refused export grew the store: %s", after)
	}
	// A later claim of the same item shares its budget.
	if _, err := export(SlotNamespace("01ITEM", 2)); !errors.Is(err, ErrExportBudget) {
		t.Fatalf("next generation: %v", err)
	}
	if _, err := export(SlotNamespace("01OTHER", 1)); err != nil {
		t.Fatalf("another item: %v", err)
	}
	path, err := exportUsagePath(f.store, "01ITEM")
	if err != nil {
		t.Fatal(err)
	}
	usage, err := loadExportUsage(path, time.Now())
	if err != nil || usage.Bytes != spent {
		t.Fatalf("usage %+v, %v; want %d bytes", usage, err, spent)
	}
	// The window ends.
	usage.Start = usage.Start.Add(-ExportBudgetWindow)
	if err := saveExportUsage(path, usage); err != nil {
		t.Fatal(err)
	}
	if _, err := export(f.refs); err != nil {
		t.Fatalf("after the window: %v", err)
	}
	// A damaged record spends the budget rather than lifting it.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := export(f.refs); !errors.Is(err, ErrExportBudget) {
		t.Fatalf("damaged record: %v", err)
	}
}

func TestExportUsagePathRefusesEscapes(t *testing.T) {
	for _, item := range []string{"", "..", "a/b", `a\b`, "a.json"} {
		if _, err := exportUsagePath("/store", item); err == nil {
			t.Errorf("%q accepted", item)
		}
	}
	if (SlotRefs{Prefix: "refs/heads/x"}).Item() != "" || SlotNamespace("01ITEM", 3).Item() != "01ITEM" {
		t.Fatal("item of refs")
	}
}
