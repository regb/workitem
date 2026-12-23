package coordinator

import (
	"bytes"
	"context"
	"os"
	"sort"
	"time"

	bolt "go.etcd.io/bbolt"
)

// DatabaseUsage is the size of the database file and what fills it.
type DatabaseUsage struct {
	SizeBytes uint64
	// FreeBytes are pages of the file that hold nothing: later writes reuse
	// them, and compaction at a daemon start gives them back.
	FreeBytes uint64
	// Contents, largest first, are as of MeasuredAt: walking the database is
	// too slow for each request. Empty until first measured.
	Contents   []DatabaseContent
	MeasuredAt time.Time
}

// DatabaseContent is one kind of record. Bytes count keys and values, not
// the pages' own overhead.
type DatabaseContent struct {
	Name    string
	Entries uint64
	Bytes   uint64
}

// contentNames are what people call the buckets that grow; others go by
// their own name.
var contentNames = map[string]string{
	string(bucketCommands):       "command receipts",
	string(bucketDomainCommands): "command receipts",
	string(bucketEvents):         "event history",
	string(bucketEventIDs):       "event IDs",
}

// measureChunk is how many entries one read transaction measures: a long one
// would keep pages other writes free from being reused.
const measureChunk = 5000

// Usage reports the database's size now and its contents as last measured.
func (d *Database) Usage() (DatabaseUsage, error) {
	usage := DatabaseUsage{}
	if measured := d.contents.Load(); measured != nil {
		usage = *measured
	}
	info, err := os.Stat(d.path)
	if err != nil {
		return usage, err
	}
	stats := d.db.Stats()
	usage.SizeBytes = uint64(info.Size())
	usage.FreeBytes = uint64(stats.FreePageN+stats.PendingPageN) * uint64(d.db.Info().PageSize)
	return usage, nil
}

// MeasureContents walks the database and keeps what fills it for Usage.
func (d *Database) MeasureContents(ctx context.Context) error {
	var buckets [][]byte
	if err := d.db.View(func(tx *bolt.Tx) error {
		return tx.ForEach(func(name []byte, _ *bolt.Bucket) error {
			buckets = append(buckets, bytes.Clone(name))
			return nil
		})
	}); err != nil {
		return err
	}
	byName := map[string]*DatabaseContent{}
	for _, bucket := range buckets {
		name := string(bucket)
		if known := contentNames[name]; known != "" {
			name = known
		}
		if byName[name] == nil {
			byName[name] = &DatabaseContent{Name: name}
		}
		if err := d.measureBucket(ctx, [][]byte{bucket}, byName[name]); err != nil {
			return err
		}
	}
	measured := &DatabaseUsage{MeasuredAt: time.Now().UTC()}
	for _, content := range byName {
		if content.Entries > 0 {
			measured.Contents = append(measured.Contents, *content)
		}
	}
	sort.Slice(measured.Contents, func(i, j int) bool {
		a, b := measured.Contents[i], measured.Contents[j]
		return a.Bytes > b.Bytes || a.Bytes == b.Bytes && a.Name < b.Name
	})
	d.contents.Store(measured)
	return nil
}

// measureBucket adds the entries of the bucket at path, and of those in it.
func (d *Database) measureBucket(ctx context.Context, path [][]byte, total *DatabaseContent) error {
	var after []byte
	var nested [][]byte
	for done := false; !done; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := d.db.View(func(tx *bolt.Tx) error {
			bucket := tx.Bucket(path[0])
			for _, name := range path[1:] {
				if bucket != nil {
					bucket = bucket.Bucket(name)
				}
			}
			if bucket == nil {
				done = true
				return nil
			}
			cursor := bucket.Cursor()
			key, value := cursor.Seek(after)
			if after != nil && bytes.Equal(key, after) {
				key, value = cursor.Next()
			}
			for n := 0; key != nil && n < measureChunk; n++ {
				if value == nil {
					nested = append(nested, bytes.Clone(key))
				} else {
					total.Entries++
					total.Bytes += uint64(len(key) + len(value))
				}
				after = bytes.Clone(key)
				key, value = cursor.Next()
			}
			done = key == nil
			return nil
		}); err != nil {
			return err
		}
	}
	for _, name := range nested {
		if err := d.measureBucket(ctx, append(path[:len(path):len(path)], name), total); err != nil {
			return err
		}
	}
	return nil
}
