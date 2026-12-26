package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/regb/workitem/internal/apperr"
	bolt "go.etcd.io/bbolt"
)

// A command receipt, in the commands and domain_commands buckets, holds the
// first result of a command, so that a retry returns it instead of running
// the command again. Receipts are pruned after a retention. What outlives
// them is the event history and its IDs: an event's ID derives from its
// command's, so a retry past the retention is refused (receiptExpiredTx)
// rather than run again. A command that changed nothing left no event; its
// retry is judged afresh, against its expected revision.
//
// Of the history, only what runtimes reported (turns, tools, messages) is
// pruned, after the same retention: it is most of the history, and the
// native conversations keep its substance. The projections keep its latest
// state. One reported again after that is recorded again; a runtime repeats
// only what it reported last, so that changes no state.

const (
	// runtimeReceiptPrefix names the receipts earlier builds stored for each
	// runtime event. A runtime event is now its own receipt, found by its ID
	// (commitEvent), so these are read by nothing and pruned at any age.
	runtimeReceiptPrefix = "runtime-event:"

	// runtimeActor is the actor of the events runtimes report.
	runtimeActor = "runtime"

	maintenanceInterval = time.Hour
	// A pruning batch looks at up to pruneScan receipts and deletes up to
	// pruneBatch in one write, then leaves the database to others for
	// prunePause times as long as the write took.
	pruneScan     = 1000
	pruneBatch    = 200
	prunePause    = 4
	prunePauseMin = 10 * time.Millisecond
)

// runtimeActorField is how an encoded event says so.
var runtimeActorField = []byte(`"actor":"runtime"`)

// receiptExpiredTx refuses a command that has no receipt but left an event:
// it ran, and its receipt was pruned.
func receiptExpiredTx(tx *bolt.Tx, commandID string) error {
	if tx.Bucket(bucketEventIDs).Get([]byte(domainEventID(commandID, 0))) == nil {
		return nil
	}
	return apperr.Preconditionf("command id %s was already used and its receipt has expired; inspect the current state instead of retrying", commandID)
}

// receiptTime is when a receipt was stored, or zero when it does not say.
func receiptTime(value []byte) time.Time {
	type stamp struct {
		CommittedAt time.Time `json:"committed_at"`
		CreatedAt   time.Time `json:"created_at"`
	}
	// Each kind of command wraps its receipt in keys of its own.
	var receipt struct {
		CommittedAt time.Time `json:"committed_at"`
		Manifest    stamp     `json:"result"`
		Store       stamp     `json:"store_result"`
		Create      stamp     `json:"create_result"`
		Register    stamp     `json:"repository_command"`
		Upstream    stamp     `json:"repository_upstream_command"`
		Archive     stamp     `json:"repository_archive_command"`
		Rename      stamp     `json:"repository_rename_command"`
	}
	if json.Unmarshal(value, &receipt) != nil {
		return time.Time{}
	}
	for _, at := range []time.Time{receipt.CommittedAt, receipt.Manifest.CommittedAt, receipt.Store.CommittedAt, receipt.Create.CommittedAt, receipt.Register.CreatedAt, receipt.Upstream.CreatedAt, receipt.Archive.CreatedAt, receipt.Rename.CreatedAt} {
		if !at.IsZero() {
			return at
		}
	}
	return time.Time{}
}

// PruneReceipts deletes the receipts older than retention at now, or none
// but those nothing reads when retention is zero. It works in small batches,
// each its own write, so other writes wait for one batch at most and an
// interrupted run loses nothing: the next one starts over with what is left.
// A receipt whose native write is still pending stays, as does one that does
// not say when it was stored.
func (d *Database) PruneReceipts(ctx context.Context, now time.Time, retention time.Duration) (int, error) {
	removed := 0
	for _, bucket := range [][]byte{bucketCommands, bucketDomainCommands} {
		var after []byte
		for {
			if err := ctx.Err(); err != nil {
				return removed, err
			}
			expired, next, err := d.expiredReceipts(bucket, after, now, retention)
			if err != nil {
				return removed, err
			}
			if len(expired) > 0 {
				started := time.Now()
				if err := d.db.Update(func(tx *bolt.Tx) error {
					for _, key := range expired {
						if err := tx.Bucket(bucket).Delete(key); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					return removed, err
				}
				removed += len(expired)
				select {
				case <-ctx.Done():
				case <-time.After(max(prunePauseMin, prunePause*time.Since(started))):
				}
			}
			if next == nil {
				break
			}
			after = next
		}
	}
	return removed, nil
}

// expiredReceipts reads one batch of a bucket's receipts past the key after,
// and returns the keys to delete and the last key read, nil at the end.
func (d *Database) expiredReceipts(bucket, after []byte, now time.Time, retention time.Duration) (expired [][]byte, next []byte, err error) {
	err = d.db.View(func(tx *bolt.Tx) error {
		pending := tx.Bucket(bucketPendingWrites)
		cursor := tx.Bucket(bucket).Cursor()
		key, value := cursor.Seek(after)
		if after != nil && bytes.Equal(key, after) {
			key, value = cursor.Next()
		}
		for scanned := 0; key != nil; key, value = cursor.Next() {
			drop := bytes.HasPrefix(key, []byte(runtimeReceiptPrefix))
			if !drop && retention > 0 && pending.Get(key) == nil {
				at := receiptTime(value)
				drop = !at.IsZero() && now.Sub(at) > retention
			}
			if drop {
				expired = append(expired, bytes.Clone(key))
			}
			if scanned++; scanned == pruneScan || len(expired) == pruneBatch {
				next = bytes.Clone(key)
				return nil
			}
		}
		return nil
	})
	return expired, next, err
}

// PruneRuntimeEvents deletes the events runtimes reported longer than
// retention before now, or none when retention is zero. It works in batches
// as PruneReceipts does, and starts where the last run found nothing older.
func (d *Database) PruneRuntimeEvents(ctx context.Context, now time.Time, retention time.Duration) (int, error) {
	if retention <= 0 {
		return 0, nil
	}
	removed, next := 0, d.prunedEvents.Load()
	// The first event that stays only because it is recent: the next run
	// starts there.
	recent := uint64(0)
	for {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		type expiredEvent struct{ sequence, id []byte }
		var expired []expiredEvent
		done := false
		err := d.db.View(func(tx *bolt.Tx) error {
			cursor := tx.Bucket(bucketEvents).Cursor()
			key, value := cursor.Seek(encodeUint64(next))
			for scanned := 0; key != nil && scanned < pruneScan && len(expired) < pruneBatch; key, value = cursor.Next() {
				scanned++
				sequence := decodeUint64(key)
				next = sequence + 1
				if !bytes.Contains(value, runtimeActorField) {
					continue
				}
				var event DomainEvent
				if err := json.Unmarshal(value, &event); err != nil {
					return fmt.Errorf("read event %d: %w", sequence, err)
				}
				switch {
				case event.Actor != runtimeActor:
				case now.Sub(event.Timestamp) > retention:
					expired = append(expired, expiredEvent{bytes.Clone(key), []byte(event.ID)})
				case recent == 0:
					recent = sequence
				}
			}
			done = key == nil
			return nil
		})
		if err != nil {
			return removed, err
		}
		if len(expired) > 0 {
			started := time.Now()
			if err := d.db.Update(func(tx *bolt.Tx) error {
				for _, event := range expired {
					if err := tx.Bucket(bucketEvents).Delete(event.sequence); err != nil {
						return err
					}
					if err := tx.Bucket(bucketEventIDs).Delete(event.id); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return removed, err
			}
			removed += len(expired)
			select {
			case <-ctx.Done():
			case <-time.After(max(prunePauseMin, prunePause*time.Since(started))):
			}
		}
		if done {
			if recent == 0 {
				recent = next
			}
			d.prunedEvents.Store(recent)
			return removed, nil
		}
	}
}

// maintainDatabase prunes receipts and old runtime events, and measures what fills the database,
// when the daemon starts and every maintenanceInterval.
func (s *Server) maintainDatabase(ctx context.Context) {
	defer s.wg.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-s.closed:
			cancel()
		case <-ctx.Done():
		}
	}()
	ticker := time.NewTicker(maintenanceInterval)
	defer ticker.Stop()
	report := func(what string, err error) {
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "wi: %s: %v\n", what, err)
		}
	}
	for {
		report("measure database", s.database.MeasureContents(ctx))
		removed, err := s.database.PruneReceipts(ctx, time.Now(), s.receiptRetention)
		report("prune command receipts", err)
		events, err := s.database.PruneRuntimeEvents(ctx, time.Now(), s.receiptRetention)
		report("prune agent events", err)
		if removed > 0 {
			fmt.Fprintf(os.Stderr, "wi: pruned %d command receipts\n", removed)
		}
		if events > 0 {
			fmt.Fprintf(os.Stderr, "wi: pruned %d agent events\n", events)
		}
		if removed+events > 0 {
			report("measure database", s.database.MeasureContents(ctx))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
