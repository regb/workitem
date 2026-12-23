package coordinator

import (
	bolt "go.etcd.io/bbolt"
)

// NotifyAll publishes changes to repository/profile state that affect many items.
func (d *Database) NotifyAll() { d.changes.recordAll() }

// NotifyItems wakes change readers of the given items, for state the daemon
// keeps outside the database that changes how they are shown, such as a job
// starting their agent.
func (d *Database) NotifyItems(itemIDs ...string) { d.changes.record(itemIDs...) }

// updateNotify commits a write to state many items or clients show, such as
// agent profiles, schedules or a repository's environment, and wakes change
// readers once it is durable. Writes made through it cannot forget to.
func (d *Database) updateNotify(fn func(*bolt.Tx) error) error {
	err := d.db.Update(fn)
	if err == nil {
		d.changes.recordAll()
	}
	return err
}

// ChangesSnapshot returns an atomic change-feed snapshot and its wakeup signal.
func (d *Database) ChangesSnapshot(epoch string, after uint64) (ChangesResult, <-chan struct{}) {
	return d.changes.since(epoch, after)
}

// Database is the daemon's sole structured-state writer. It is exposed for
// in-process API composition, never to a remote client.
func (s *Server) Database() *Database { return s.database }

// CreatedItem names the item an API creation's idempotency key created, from
// the item's creation event: the key holds for as long as history does,
// however old the creation's receipt.
func (d *Database) CreatedItem(commandID string) (string, bool, error) {
	var event DomainEvent
	found := false
	err := d.db.View(func(tx *bolt.Tx) error {
		var err error
		event, found, err = recordedEventTx(tx, domainEventID(commandID, 0))
		return err
	})
	return event.ItemID, found, err
}
