package git

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// exchangeFixture is a bare store with main and an item branch, and a slot
// clone seeded from it, as the store side of a clone slot sees them.
type exchangeFixture struct {
	t           *testing.T
	store, slot string
	main        string
	refs        SlotRefs
}

func runGit(t *testing.T, dir string, stdin []byte, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Slot", "GIT_AUTHOR_EMAIL=slot@example.invalid", "GIT_COMMITTER_NAME=Slot", "GIT_COMMITTER_EMAIL=slot@example.invalid")
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("git %v: %v %s", args, err, stderr)
	}
	return strings.TrimSpace(string(out))
}

func newExchangeFixture(t *testing.T) exchangeFixture {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	runGit(t, root, nil, "init", "-q", "-b", "main", source)
	if err := os.WriteFile(filepath.Join(source, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, source, nil, "add", "a.txt")
	runGit(t, source, nil, "commit", "-q", "-m", "initial")
	store := filepath.Join(root, "store.git")
	runGit(t, root, nil, "clone", "-q", "--bare", source, store)
	main := runGit(t, store, nil, "rev-parse", "refs/heads/main")
	runGit(t, store, nil, "update-ref", "refs/heads/item", main)
	slot := filepath.Join(root, "slot")
	runGit(t, root, nil, "clone", "-q", "--no-local", "-b", "item", store, slot)
	runGit(t, root, nil, "-C", store, "branch", "-q", "-f", "item", main)
	runGit(t, slot, nil, "checkout", "-q", "-B", "item", main)
	runGit(t, slot, nil, "remote", "remove", "origin")
	return exchangeFixture{t: t, store: store, slot: slot, main: main, refs: SlotNamespace("01ITEM", 1)}
}

// snapshot makes the slot's export: a snapshot commit with HEAD as parent.
func (f exchangeFixture) snapshot() string {
	f.t.Helper()
	tree := runGit(f.t, f.slot, nil, "write-tree")
	head := runGit(f.t, f.slot, nil, "rev-parse", "HEAD")
	snapshot := runGit(f.t, f.slot, []byte("snapshot"), "commit-tree", tree, "-p", head)
	runGit(f.t, f.slot, nil, "update-ref", ExportSnapshotRef, snapshot)
	return snapshot
}

// bundle writes a bundle of the slot's revs to a file.
func (f exchangeFixture) bundle(revs ...string) string {
	f.t.Helper()
	path := filepath.Join(f.t.TempDir(), "export.bundle")
	runGit(f.t, f.slot, nil, append([]string{"bundle", "create", "-q", path}, revs...)...)
	return path
}

func (f exchangeFixture) fetch(path string) (ExportedSnapshot, error) {
	return New("git").FetchSlotExport(context.Background(), f.store, path, f.refs)
}

// storeRefs lists every ref of the store, to show what a refusal left.
func (f exchangeFixture) storeRefs() string {
	f.t.Helper()
	return runGit(f.t, f.store, nil, "for-each-ref", "--format=%(refname) %(objectname)")
}

// storeObjects lists the files of the store's object directory.
func (f exchangeFixture) storeObjects() string {
	f.t.Helper()
	var names []string
	root := filepath.Join(f.store, "objects")
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && p != root {
			rel, _ := filepath.Rel(root, p)
			names = append(names, rel)
		}
		return nil
	})
	return strings.Join(names, " ")
}

func (f exchangeFixture) commitInSlot(name string) string {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.slot, name), []byte(name+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	runGit(f.t, f.slot, nil, "add", name)
	runGit(f.t, f.slot, nil, "commit", "-q", "-m", name)
	return runGit(f.t, f.slot, nil, "rev-parse", "HEAD")
}

func TestFetchSlotExportIntoQuarantineOnly(t *testing.T) {
	f := newExchangeFixture(t)
	head := f.commitInSlot("b.txt")
	snapshot := f.snapshot()
	before := f.storeRefs()
	got, err := f.fetch(f.bundle(ExportSnapshotRef, "^"+f.main))
	if err != nil {
		t.Fatal(err)
	}
	if got.Head != head || got.Snapshot != snapshot || got.Time.IsZero() {
		t.Fatalf("%+v", got)
	}
	ref, _ := New("git").StoreRef(context.Background(), f.store, f.refs.Head())
	if ref != head {
		t.Fatalf("quarantine head %s", ref)
	}
	// Only the quarantine refs are new; no branch moved.
	after := f.storeRefs()
	for _, line := range strings.Split(after, "\n") {
		if !strings.Contains(before, line) && !strings.HasPrefix(line, f.refs.Prefix+"/") {
			t.Fatalf("export changed %s", line)
		}
	}
}

func TestFetchSlotExportRefusesHostileBundles(t *testing.T) {
	cases := map[string]func(f exchangeFixture) string{
		"a branch beside the snapshot": func(f exchangeFixture) string {
			f.commitInSlot("b.txt")
			f.snapshot()
			runGit(t, f.slot, nil, "update-ref", "refs/heads/main", "HEAD")
			return f.bundle(ExportSnapshotRef, "refs/heads/main", "^"+f.main)
		},
		"another ref instead of the snapshot": func(f exchangeFixture) string {
			f.commitInSlot("b.txt")
			return f.bundle("refs/heads/item", "^"+f.main)
		},
		"a snapshot with two parents": func(f exchangeFixture) string {
			head := f.commitInSlot("b.txt")
			tree := runGit(t, f.slot, nil, "write-tree")
			merge := runGit(t, f.slot, []byte("two"), "commit-tree", tree, "-p", head, "-p", f.main)
			runGit(t, f.slot, nil, "update-ref", ExportSnapshotRef, merge)
			return f.bundle(ExportSnapshotRef, "^"+f.main)
		},
		"a snapshot with no parent": func(f exchangeFixture) string {
			tree := runGit(t, f.slot, nil, "write-tree")
			root := runGit(t, f.slot, []byte("root"), "commit-tree", tree)
			runGit(t, f.slot, nil, "update-ref", ExportSnapshotRef, root)
			return f.bundle(ExportSnapshotRef)
		},
		"garbage": func(f exchangeFixture) string {
			path := filepath.Join(t.TempDir(), "garbage.bundle")
			os.WriteFile(path, []byte("# v2 git bundle\nnot a bundle at all\n"), 0o600)
			return path
		},
		"a truncated bundle": func(f exchangeFixture) string {
			f.commitInSlot("b.txt")
			f.snapshot()
			path := f.bundle(ExportSnapshotRef, "^"+f.main)
			data, _ := os.ReadFile(path)
			os.WriteFile(path, data[:len(data)-30], 0o600)
			return path
		},
		"prerequisites the store lacks": func(f exchangeFixture) string {
			private := f.commitInSlot("private.txt")
			f.commitInSlot("b.txt")
			f.snapshot()
			return f.bundle(ExportSnapshotRef, "^"+private)
		},
		"an object that fails checks": func(f exchangeFixture) string {
			// A tree whose entry is named "..": refused by fsck.
			blob := runGit(t, f.slot, []byte("x\n"), "hash-object", "-w", "--stdin")
			raw := append([]byte("100644 ..\x00"), mustHex(t, blob)...)
			tree := runGit(t, f.slot, raw, "hash-object", "-t", "tree", "-w", "--literally", "--stdin")
			head := runGit(t, f.slot, nil, "rev-parse", "HEAD")
			commit := runGit(t, f.slot, []byte("bad"), "commit-tree", tree, "-p", head)
			snapshot := runGit(t, f.slot, []byte("snapshot"), "commit-tree", tree, "-p", commit)
			runGit(t, f.slot, nil, "update-ref", ExportSnapshotRef, snapshot)
			return f.bundle(ExportSnapshotRef, "^"+f.main)
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			f := newExchangeFixture(t)
			path := build(f)
			before := f.storeRefs()
			objects := f.storeObjects()
			got, err := f.fetch(path)
			if err == nil {
				t.Fatalf("accepted: %+v", got)
			}
			t.Log(err)
			// Nothing of a refused export stays in the store's objects, nor
			// does its quarantine.
			if after := f.storeObjects(); after != objects {
				t.Fatalf("refused export left objects:\nbefore %s\nafter  %s", objects, after)
			}
			for _, line := range strings.Split(f.storeRefs(), "\n") {
				if !strings.Contains(before, line) {
					t.Fatalf("refused export changed %s", line)
				}
			}
			if branch := runGit(t, f.store, nil, "rev-parse", "refs/heads/main"); branch != f.main {
				t.Fatal("main moved")
			}
		})
	}
}

// The export's time is when the daemon received it, not the date the slot
// gave its snapshot.
func TestFetchSlotExportRecordsReceiveTime(t *testing.T) {
	f := newExchangeFixture(t)
	f.commitInSlot("b.txt")
	tree := runGit(t, f.slot, nil, "write-tree")
	head := runGit(t, f.slot, nil, "rev-parse", "HEAD")
	cmd := exec.Command("git", "-C", f.slot, "commit-tree", tree, "-p", head, "-m", "dated")
	cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE=2001-01-01T00:00:00Z", "GIT_COMMITTER_NAME=s", "GIT_COMMITTER_EMAIL=s@x", "GIT_AUTHOR_NAME=s", "GIT_AUTHOR_EMAIL=s@x")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	snapshot := strings.TrimSpace(string(out))
	runGit(t, f.slot, nil, "update-ref", ExportSnapshotRef, snapshot)
	start := time.Now().Add(-2 * time.Second)
	got, err := f.fetch(f.bundle(ExportSnapshotRef, "^"+f.main))
	if err != nil {
		t.Fatal(err)
	}
	if got.Time.Before(start) {
		t.Fatalf("export time %s is the slot's", got.Time)
	}
	stored, err := New("git").SlotExportTime(context.Background(), f.store, f.refs, snapshot)
	if err != nil || !stored.Equal(got.Time) {
		t.Fatalf("stored time %s, %v; want %s", stored, err, got.Time)
	}
	// Without a receive record (an older export), the snapshot's date.
	runGit(t, f.store, nil, "update-ref", "-d", f.refs.Received())
	if old, err := New("git").SlotExportTime(context.Background(), f.store, f.refs, snapshot); err != nil || old.Year() != 2001 {
		t.Fatal(old, err)
	}
}

// The store's Git refuses a bad object in an export: the probe clone slots
// require at claim and in the placement doctor.
func TestCheckExportObjectChecks(t *testing.T) {
	if err := New("git").probeExportObjectChecks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := New("git").CheckExportObjectChecks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := New(filepath.Join(t.TempDir(), "no-git")).CheckExportObjectChecks(context.Background()); err == nil {
		t.Fatal("a missing Git passed the probe")
	}
}

// A slot that sends large exports the store refuses, again and again, does
// not grow the store: refused objects never leave the quarantine.
func TestRepeatedRefusedExportsDoNotGrowTheStore(t *testing.T) {
	f := newExchangeFixture(t)
	objects := f.storeObjects()
	for i := 0; i < 3; i++ {
		f.commitInSlot(fmt.Sprintf("c%d.txt", i))
		data := make([]byte, 4<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.slot, "large.bin"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, f.slot, nil, "add", "large.bin")
		tree := runGit(t, f.slot, nil, "write-tree")
		head := runGit(t, f.slot, nil, "rev-parse", "HEAD")
		// Two parents: refused after its objects arrived and passed checks.
		merge := runGit(t, f.slot, []byte("two"), "commit-tree", tree, "-p", head, "-p", f.main)
		runGit(t, f.slot, nil, "update-ref", ExportSnapshotRef, merge)
		path := f.bundle(ExportSnapshotRef, "^"+f.main)
		if info, _ := os.Stat(path); info.Size() < 4<<20 {
			t.Fatalf("bundle of %d bytes", info.Size())
		}
		if _, err := f.fetch(path); err == nil {
			t.Fatal("accepted")
		}
		if after := f.storeObjects(); after != objects {
			t.Fatalf("export %d grew the store: %s", i, after)
		}
	}
}

func TestFetchSlotExportRefusesHugeBundle(t *testing.T) {
	f := newExchangeFixture(t)
	f.commitInSlot("b.txt")
	f.snapshot()
	path := f.bundle(ExportSnapshotRef, "^"+f.main)
	saved := MaxExportBundle
	MaxExportBundle = 64
	defer func() { MaxExportBundle = saved }()
	if _, err := f.fetch(path); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatal(err)
	}
}

func TestUpdateStoreRefsIsAllOrNothing(t *testing.T) {
	f := newExchangeFixture(t)
	g := New("git")
	head := f.commitInSlot("b.txt")
	f.snapshot()
	if _, err := f.fetch(f.bundle(ExportSnapshotRef, "^"+f.main)); err != nil {
		t.Fatal(err)
	}
	err := g.UpdateStoreRefs(context.Background(), f.store, []RefUpdate{{Ref: "refs/heads/item", New: head, Old: f.main}, {Ref: f.refs.Base(), New: head, Old: head}})
	if err == nil {
		t.Fatal("a failed compare-and-swap applied")
	}
	if item, _ := g.StoreRef(context.Background(), f.store, "refs/heads/item"); item != f.main {
		t.Fatal("half a transaction applied")
	}
	if err := g.UpdateStoreRefs(context.Background(), f.store, []RefUpdate{{Ref: "refs/heads/item", New: head, Old: f.main}, {Ref: f.refs.Base(), New: head, Old: RefAbsent}}); err != nil {
		t.Fatal(err)
	}
	if err := g.DeleteStoreRef(context.Background(), f.store, "refs/heads/item"); err == nil {
		t.Fatal("deleted a ref outside the slot namespace")
	}
	if err := g.DeleteStoreRefs(context.Background(), f.store, f.refs); err != nil {
		t.Fatal(err)
	}
	if refs := runGit(t, f.store, nil, "for-each-ref", f.refs.Prefix+"/"); refs != "" {
		t.Fatal(refs)
	}
}

func TestBundleForSlotSendsOnlyWhatIsNew(t *testing.T) {
	f := newExchangeFixture(t)
	g := New("git")
	ctx := context.Background()
	var full bytes.Buffer
	wrote, err := g.BundleForSlot(ctx, f.store, []string{"refs/heads/main"}, nil, &full)
	if err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	var none bytes.Buffer
	if wrote, err := g.BundleForSlot(ctx, f.store, []string{"refs/heads/main"}, []string{f.main}, &none); err != nil || wrote || none.Len() != 0 {
		t.Fatal("sent what the slot has", wrote, err)
	}
	// A commit the store does not know is ignored, not an error.
	unknown := strings.Repeat("ab", 20)
	var incremental bytes.Buffer
	next := runGit(t, f.store, []byte("next"), "commit-tree", runGit(t, f.store, nil, "rev-parse", "main^{tree}"), "-p", f.main)
	runGit(t, f.store, nil, "update-ref", "refs/heads/main", next)
	if wrote, err := g.BundleForSlot(ctx, f.store, []string{"refs/heads/main"}, []string{f.main, unknown}, &incremental); err != nil || !wrote || incremental.Len() >= full.Len()+200 {
		t.Fatal(wrote, err, incremental.Len(), full.Len())
	}
	if _, err := g.BundleForSlot(ctx, f.store, []string{"main"}, nil, &incremental); err == nil {
		t.Fatal("bundled a short ref name")
	}
}

func mustHex(t *testing.T, value string) []byte {
	t.Helper()
	out := make([]byte, len(value)/2)
	for i := range out {
		var b byte
		for _, c := range value[2*i : 2*i+2] {
			b <<= 4
			switch {
			case c >= '0' && c <= '9':
				b |= byte(c - '0')
			case c >= 'a' && c <= 'f':
				b |= byte(c-'a') + 10
			}
		}
		out[i] = b
	}
	return out
}

// A ref that cannot be resolved for a reason other than its absence fails
// with what Git said, so a one-off failure explains itself.
func TestStoreRefReportsGitsReason(t *testing.T) {
	store := t.TempDir()
	if err := exec.Command("git", "init", "-q", "--bare", store).Run(); err != nil {
		t.Fatal(err)
	}
	c := New("git")
	if sha, err := c.StoreRef(context.Background(), store, "refs/wi/slot/x/1/base"); err != nil || sha != "" {
		t.Fatalf("an absent ref: %q, %v", sha, err)
	}
	_, err := c.StoreRef(context.Background(), filepath.Join(store, "missing"), "refs/wi/slot/x/1/base")
	if err == nil || !strings.Contains(err.Error(), "exit status 128") || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("an unreadable store: %v", err)
	}
}
