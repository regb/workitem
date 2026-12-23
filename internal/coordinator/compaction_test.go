package coordinator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/diskspace"
	bolt "go.etcd.io/bbolt"
)

func testCompaction(root string) compaction {
	return compaction{path: DatabasePath(root), free: diskspace.Statfs, announce: func(string) func() { return func() {} }}
}

// sparseDatabase is a closed database most of which is free, and its size.
func sparseDatabase(t *testing.T) (string, int64) {
	t.Helper()
	now := time.Now().UTC()
	db, root := itemDatabase(t, testManifest(importTestID, "sparse", "Sparse", now))
	junk := []byte("junk")
	if err := db.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.CreateBucket(junk)
		if err != nil {
			return err
		}
		for i := range uint64(200) {
			if err := bucket.Put(encodeUint64(i), make([]byte, 16<<10)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.db.Update(func(tx *bolt.Tx) error { return tx.DeleteBucket(junk) }); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return root, databaseSize(t, root)
}

func databaseSize(t *testing.T, root string) int64 {
	t.Helper()
	info, err := os.Stat(DatabasePath(root))
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// requireUsable opens the database as the daemon does and reads its item.
func requireUsable(t *testing.T, root string) {
	t.Helper()
	db, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if canonical, err := db.CanonicalManifest(importTestID); err != nil || canonical.Manifest.Title != "Sparse" {
		t.Fatalf("%+v %v", canonical, err)
	}
}

func requireNoCopy(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Stat(compactPath(DatabasePath(root))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a copy was left: %v", err)
	}
}

func TestCompactionGivesSpaceBackOnce(t *testing.T) {
	root, before := sparseDatabase(t)
	announced, done := "", false
	c := testCompaction(root)
	c.announce = func(message string) func() { announced = message; return func() { done = true } }
	if err := c.run(); err != nil {
		t.Fatal(err)
	}
	after := databaseSize(t, root)
	if after >= before/2 || !strings.Contains(announced, "compacting") || !done {
		t.Fatalf("size %d, was %d; announced %q, done %v", after, before, announced, done)
	}
	if info, _ := os.Stat(DatabasePath(root)); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	requireNoCopy(t, root)
	requireUsable(t, root)
	announced = ""
	if err := c.run(); err != nil || announced != "" {
		t.Fatalf("compacted again: %q %v", announced, err)
	}
}

// Whenever a compaction stops, the database is the one from before, whole,
// and the next run compacts it despite what the first left behind.
func TestCompactionInterrupted(t *testing.T) {
	for _, step := range []string{"copy", "rename"} {
		t.Run(step, func(t *testing.T) {
			root, before := sparseDatabase(t)
			interrupted := errors.New("interrupted")
			c := testCompaction(root)
			c.step = func(name string) error {
				if name == step {
					return interrupted
				}
				return nil
			}
			if err := c.run(); !errors.Is(err, interrupted) {
				t.Fatal(err)
			}
			if size := databaseSize(t, root); size != before {
				t.Fatalf("size %d, was %d", size, before)
			}
			// A killed daemon also leaves its partial copy.
			if err := os.WriteFile(compactPath(DatabasePath(root)), []byte("partial"), 0o600); err != nil {
				t.Fatal(err)
			}
			requireUsable(t, root)
			if err := testCompaction(root).run(); err != nil || databaseSize(t, root) >= before/2 {
				t.Fatalf("size %d, was %d: %v", databaseSize(t, root), before, err)
			}
			requireNoCopy(t, root)
			requireUsable(t, root)
		})
	}
}

func TestCompactionLeavesTheDatabaseAlone(t *testing.T) {
	root, before := sparseDatabase(t)
	full := testCompaction(root)
	full.free = func(string) (diskspace.Usage, error) { return diskspace.Usage{Free: compactReserve}, nil }
	if err := full.run(); err == nil || !strings.Contains(err.Error(), "disk space") {
		t.Fatalf("no disk space: %v", err)
	}
	small := testCompaction(root)
	small.minimum = before + 1
	if err := small.run(); err != nil {
		t.Fatal(err)
	}
	missing := testCompaction(t.TempDir())
	if err := missing.run(); err != nil {
		t.Fatal(err)
	}
	setSchema := func(schema uint64) {
		raw, err := bolt.Open(DatabasePath(root), 0o600, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		if err := raw.Update(func(tx *bolt.Tx) error {
			return tx.Bucket(bucketMeta).Put(keySchemaVersion, encodeUint64(schema))
		}); err != nil {
			t.Fatal(err)
		}
	}
	setSchema(SchemaVersion - 1) // its upgrade backs it up first
	if err := testCompaction(root).run(); err != nil {
		t.Fatal(err)
	}
	setSchema(SchemaVersion)
	if size := databaseSize(t, root); size != before {
		t.Fatalf("size %d, was %d", size, before)
	}
	requireUsable(t, root)
}

func TestSameContentsFindsDifferences(t *testing.T) {
	open := func(value string, sequence uint64) *bolt.DB {
		db, err := bolt.Open(filepath.Join(t.TempDir(), "db"), 0o600, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if err := db.Update(func(tx *bolt.Tx) error {
			outer, _ := tx.CreateBucket([]byte("outer"))
			inner, _ := outer.CreateBucket([]byte("inner"))
			_ = inner.SetSequence(sequence)
			return inner.Put([]byte("key"), []byte(value))
		}); err != nil {
			t.Fatal(err)
		}
		return db
	}
	original := open("a", 1)
	if err := sameContents(original, open("a", 1)); err != nil {
		t.Fatal(err)
	}
	if sameContents(original, open("b", 1)) == nil || sameContents(original, open("a", 2)) == nil {
		t.Fatal("a difference was not found")
	}
}

// A daemon that waited for the lock of a database replaced meanwhile opens
// the new file.
func TestOpenFollowsAReplacedDatabase(t *testing.T) {
	root := t.TempDir()
	path := DatabasePath(root)
	held, err := openBolt(path)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan *bolt.DB, 1)
	go func() {
		db, _ := openBolt(path)
		opened <- db
	}()
	time.Sleep(200 * time.Millisecond) // it waits for the lock
	replacement, err := bolt.Open(path+".new", 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := replacement.Update(func(tx *bolt.Tx) error { _, err := tx.CreateBucket([]byte("new")); return err }); err != nil {
		t.Fatal(err)
	}
	replacement.Close()
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	held.Close()
	db := <-opened
	if db == nil {
		t.Fatal("not opened")
	}
	defer db.Close()
	if err := db.View(func(tx *bolt.Tx) error {
		if tx.Bucket([]byte("new")) == nil {
			return errors.New("opened the replaced file")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStartupNoticeLastsWhileItsDaemonDoes(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	if notice := StartupNotice(state); notice != "" {
		t.Fatal(notice)
	}
	done := announceStartup(state, "compacting")
	if notice := StartupNotice(state); notice != "compacting" {
		t.Fatalf("notice %q", notice)
	}
	done()
	if notice := StartupNotice(state); notice != "" {
		t.Fatalf("after: %q", notice)
	}
	path := filepath.Join(state, startupNoticeFile)
	if err := os.WriteFile(path, []byte("dead"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * startupNoticeStale)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if notice := StartupNotice(state); notice != "" {
		t.Fatalf("a dead daemon's notice: %q", notice)
	}
}
