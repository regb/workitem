package coordinator

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/regb/workitem/internal/diskspace"
	bolt "go.etcd.io/bbolt"
)

const (
	// compactMinimum is the size under which a database is never compacted.
	compactMinimum = 64 << 20
	// compactReserve is the disk space a compaction must leave free.
	compactReserve = 256 << 20
	// compactTransaction bounds one write of the copy.
	compactTransaction = 8 << 20
)

func compactPath(database string) string { return database + ".compact" }

// openBolt opens and locks a database file. A daemon starting while another
// compacts may wait for the lock of the file that is being replaced: the
// lock it then gets is worth nothing, so it opens the new file.
func openBolt(path string) (*bolt.DB, error) {
	for {
		var opened os.FileInfo
		db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 2 * time.Second, OpenFile: func(name string, flag int, mode os.FileMode) (*os.File, error) {
			file, err := os.OpenFile(name, flag, mode)
			if err == nil && name == path && opened == nil {
				opened, err = file.Stat()
			}
			return file, err
		}})
		if err != nil {
			return nil, err
		}
		if current, err := os.Stat(path); err == nil && opened != nil && os.SameFile(opened, current) {
			return db, nil
		}
		if err := db.Close(); err != nil {
			return nil, err
		}
	}
}

// compaction rewrites a database file without its free pages, which bbolt
// reuses but never gives back.
type compaction struct {
	path    string
	minimum int64
	free    diskspace.FreeFunc
	// announce tells people of the work until the function it returns is
	// called.
	announce func(message string) (done func())
	// step, in tests, interrupts the compaction as it reaches a step.
	step func(name string) error
}

// run compacts the database when at least half of it is free. The copy is
// written beside it, compared with it and synced, and only then renamed over
// it, all under the database's lock: interrupted at any point, one complete
// database is in place, and a partial copy is removed by the next run. A
// database of another schema is left for the upgrade, whose backup must
// match it.
func (c compaction) run() error {
	info, err := os.Stat(c.path)
	if errors.Is(err, os.ErrNotExist) || err == nil && info.Size() < c.minimum {
		return nil
	}
	if err != nil {
		return err
	}
	source, err := openBolt(c.path)
	if err != nil {
		return err
	}
	defer source.Close()
	copyPath := compactPath(c.path)
	if err := os.Remove(copyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	free := int64(source.Stats().FreePageN) * int64(source.Info().PageSize)
	if free < info.Size()/2 {
		return nil
	}
	current := false
	if err := source.View(func(tx *bolt.Tx) error {
		meta := tx.Bucket(bucketMeta)
		current = meta != nil && decodeUint64(meta.Get(keySchemaVersion)) == SchemaVersion
		return nil
	}); err != nil || !current {
		return err
	}
	used := uint64(info.Size() - free)
	disk, err := c.free(filepath.Dir(c.path))
	if err != nil {
		return fmt.Errorf("read free disk space: %w", err)
	}
	if disk.Free < used+compactReserve {
		return fmt.Errorf("%s would be freed, but the copy needs %s of disk space and %s is free", diskspace.Bytes(uint64(free)), diskspace.Bytes(used+compactReserve), diskspace.Bytes(disk.Free))
	}
	done := c.announce(fmt.Sprintf("the daemon is compacting its database before it starts, from %s to %s or less; this can take a minute", diskspace.Bytes(uint64(info.Size())), diskspace.Bytes(used)))
	defer done()
	defer os.Remove(copyPath) // the renamed copy is no longer there
	if err := c.reached("copy"); err != nil {
		return err
	}
	if err := writeCompacted(source, copyPath); err != nil {
		return err
	}
	if err := c.reached("rename"); err != nil {
		return err
	}
	if err := os.Rename(copyPath, c.path); err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(c.path))
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func (c compaction) reached(name string) error {
	if c.step == nil {
		return nil
	}
	return c.step(name)
}

// writeCompacted copies source to a new file at path, checks it and syncs it.
func writeCompacted(source *bolt.DB, path string) error {
	compacted, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 2 * time.Second, NoSync: true, PageSize: source.Info().PageSize})
	if err != nil {
		return err
	}
	defer compacted.Close()
	if err := bolt.Compact(compacted, source, compactTransaction); err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	if err := compacted.View(func(tx *bolt.Tx) error {
		// The channel is drained: the check ends only then.
		var broken error
		for err := range tx.Check() {
			broken = errors.Join(broken, err)
		}
		return broken
	}); err != nil {
		return fmt.Errorf("check the copy: %w", err)
	}
	if err := sameContents(source, compacted); err != nil {
		return fmt.Errorf("check the copy: %w", err)
	}
	if err := compacted.Sync(); err != nil {
		return err
	}
	return compacted.Close()
}

// sameContents compares every bucket, key and value of two databases.
func sameContents(a, b *bolt.DB) error {
	return a.View(func(left *bolt.Tx) error {
		return b.View(func(right *bolt.Tx) error {
			return sameEntries(left.Cursor(), right.Cursor(), left.Bucket, right.Bucket)
		})
	})
}

func sameEntries(left, right *bolt.Cursor, leftBucket, rightBucket func([]byte) *bolt.Bucket) error {
	key, value := left.First()
	otherKey, otherValue := right.First()
	for key != nil || otherKey != nil {
		if !bytes.Equal(key, otherKey) || (value == nil) != (otherValue == nil) || !bytes.Equal(value, otherValue) {
			return fmt.Errorf("it differs from the database at key %q", key)
		}
		if value == nil {
			a, b := leftBucket(key), rightBucket(key)
			if a.Sequence() != b.Sequence() {
				return fmt.Errorf("it differs from the database in the sequence of bucket %q", key)
			}
			if err := sameEntries(a.Cursor(), b.Cursor(), a.Bucket, b.Bucket); err != nil {
				return err
			}
		}
		key, value = left.Next()
		otherKey, otherValue = right.Next()
	}
	return nil
}
