package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/options"
	"github.com/regb/workitem/internal/testutil"
	"github.com/regb/workitem/internal/xdg"
	bolt "go.etcd.io/bbolt"
)

const testRetention = 7 * 24 * time.Hour

func receiptIDs(t *testing.T, db *Database) []string {
	t.Helper()
	ids := []string{}
	if err := db.db.View(func(tx *bolt.Tx) error {
		for _, bucket := range [][]byte{bucketCommands, bucketDomainCommands} {
			if err := tx.Bucket(bucket).ForEach(func(key, _ []byte) error {
				ids = append(ids, string(key))
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

func prune(t *testing.T, db *Database, now time.Time, retention time.Duration, want int) {
	t.Helper()
	if removed, err := db.PruneReceipts(t.Context(), now, retention); err != nil || removed != want {
		t.Fatalf("pruned %d receipts (%v), want %d; left %v", removed, err, want, receiptIDs(t, db))
	}
}

// A retry returns the first result while the receipt is kept, and is refused
// once it is not, without changing anything.
func TestRetryInsideAndPastTheRetention(t *testing.T) {
	now := time.Now().UTC()
	db, _ := itemDatabase(t, testManifest(importTestID, "receipts", "Receipts", now))
	canonical, _ := db.CanonicalManifest(importTestID)
	command := ManifestCommand{ID: "title-1", ProtocolVersion: ProtocolVersion, Type: CommandTitleSet, ItemID: importTestID, ExpectedRevision: &canonical.Revision, Actor: model.OperatorUser, Title: "First", CreatedAt: now}
	first, err := db.ExecuteManifestCommand(command)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(model.NewEvent(now, "attention.unread", model.OperatorUser, nil))
	store := StoreCommand{ID: "event-1", ProtocolVersion: ProtocolVersion, Operation: StoreEventAppend, ItemID: importTestID, ExpectedRevision: &first.Revision, PayloadDigest: StorePayloadDigest(payload), CreatedAt: now}
	if _, err := db.ExecuteStoreCommand(store, payload); err != nil {
		t.Fatal(err)
	}

	prune(t, db, now.Add(testRetention-time.Hour), testRetention, 0)
	if again, err := db.ExecuteManifestCommand(command); err != nil || !again.Duplicate || again.Revision != first.Revision {
		t.Fatalf("retry inside the retention: %+v %v", again, err)
	}
	prune(t, db, now.Add(100*testRetention), 0, 0) // forever
	prune(t, db, now.Add(testRetention+time.Hour), testRetention, 2)

	before, _ := db.Status()
	_, manifestErr := db.ExecuteManifestCommand(command)
	_, storeErr := db.ExecuteStoreCommand(store, payload)
	_, editErr := db.committedEdit(command)
	for _, err := range []error{manifestErr, storeErr, editErr} {
		// The usage blocker sweep recognizes "already used".
		if !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "already used") {
			t.Fatalf("retry past the retention: %v", err)
		}
	}
	if after, _ := db.Status(); after != before {
		t.Fatalf("a refused retry changed the database: %+v, was %+v", after, before)
	}
}

// Every kind of receipt says when it was stored, so each is pruned.
func TestEveryKindOfReceiptIsPruned(t *testing.T) {
	now := time.Now().UTC()
	db, _ := itemDatabase(t)
	repo := importTestID
	if _, err := db.RegisterRepository(RegisterRepositoryCommand{ID: "register", ProtocolVersion: ProtocolVersion, Repository: model.OwnedRepository{ID: repo, Name: "one", IntegrationBranch: "main", CreatedAt: now}, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RenameRepository(RenameRepositoryCommand{ID: "rename", ProtocolVersion: ProtocolVersion, RepositoryID: repo, PreviousName: "one", Name: "two", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetRepositoryArchived(SetRepositoryArchivedCommand{ID: "archive", ProtocolVersion: ProtocolVersion, RepositoryID: repo, Archived: true, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.recordRepositoryUpstream(SetRepositoryUpstreamCommand{ID: "upstream", ProtocolVersion: ProtocolVersion, RepositoryID: repo, CreatedAt: now}, nil); err != nil {
		t.Fatal(err)
	}
	registry, err := options.New(options.Definition{Name: "sample", Options: []options.Option{{Name: "flag", Type: "bool", Default: false, Repository: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetRepositorySetting(SetRepositorySettingCommand{ID: "setting", ProtocolVersion: ProtocolVersion, RepositoryID: repo, Namespace: "plugins.sample", Key: "flag", Value: json.RawMessage("true"), CreatedAt: now}, registry); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Commit(Command{ID: "commit", ProtocolVersion: ProtocolVersion, Type: "x"}, []PendingEvent{{ID: "commit:0", Type: "x", Timestamp: now}}, nil); err != nil {
		t.Fatal(err)
	}
	prune(t, db, now.Add(testRetention+time.Hour), testRetention, 6)
	if _, err := db.RenameRepository(RenameRepositoryCommand{ID: "rename", ProtocolVersion: ProtocolVersion, RepositoryID: repo, PreviousName: "one", Name: "two", CreatedAt: now}); !errors.Is(err, apperr.Precondition) {
		t.Fatalf("a pruned rename was judged afresh: %v", err)
	}
	if _, err := db.Commit(Command{ID: "commit", ProtocolVersion: ProtocolVersion, Type: "x"}, []PendingEvent{{ID: "commit:0", Type: "x", Timestamp: now}}, nil); !errors.Is(err, errDuplicateEvent) {
		t.Fatalf("a pruned commit ran again: %v", err)
	}
}

// A creation's receipt waits for its native write, and its idempotency key
// outlives the receipt.
func TestCreationKeepsItsReceiptWhilePendingAndItsKeyForever(t *testing.T) {
	now := time.Now().UTC()
	db, _ := itemDatabase(t)
	manifest := model.NewManifest(importTestID, "created", "Created", nil, false, now, model.Repository{RootAtCreation: "/repo", GitCommonDir: "/repo/.git", CreatedFromCommit: strings.Repeat("a", 40)}, model.Checkout{Specification: model.CheckoutSpecification{Kind: model.WorkspaceKindManagedSlot, Branch: model.ItemBranchName("created", importTestID)}})
	command := CreateItemCommand{ID: "create-1", ProtocolVersion: ProtocolVersion, Manifest: manifest, DescriptionDigest: DescriptionDigest(""), Actor: model.OperatorUser, CreatedAt: now}
	if _, err := db.ExecuteCreateItemCommand(command); err != nil {
		t.Fatal(err)
	}
	late := now.Add(testRetention + time.Hour)
	prune(t, db, late, testRetention, 0)
	if err := db.ClearPendingNativeWrite(command.ID); err != nil {
		t.Fatal(err)
	}
	prune(t, db, late, testRetention, 1)
	if itemID, found, err := db.CreatedItem(command.ID); err != nil || !found || itemID != importTestID {
		t.Fatalf("created item %q %v %v", itemID, found, err)
	}
	if _, found, err := db.CreatedItem("create-2"); err != nil || found {
		t.Fatalf("an unused key names an item: %v", err)
	}
	if _, err := db.ExecuteCreateItemCommand(command); !errors.Is(err, apperr.Precondition) {
		t.Fatalf("creation past the retention: %v", err)
	}
}

// legacyRuntimeReceipts stores receipts as earlier builds did for each
// runtime event.
func legacyRuntimeReceipts(t *testing.T, db *Database, count int, at time.Time) {
	t.Helper()
	if err := db.db.Update(func(tx *bolt.Tx) error {
		for i := range count {
			id := fmt.Sprintf("runtime-1:event-%05d", i)
			event := DomainEvent{ID: id, ItemID: importTestID, Type: "tool.started", Timestamp: at, Actor: "runtime", CausationID: runtimeReceiptPrefix + id}
			sequence, err := appendDomainEventTx(tx, event)
			if err != nil {
				return err
			}
			event.Sequence = sequence
			receipt, _ := json.Marshal(CommitResult{CommandID: event.CausationID, Events: []DomainEvent{event}, FinalSequence: sequence, CommittedAt: at})
			if err := tx.Bucket(bucketCommands).Put([]byte(event.CausationID), receipt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A runtime event stores no receipt; a repeated one, also of an earlier
// build whose receipt is gone, answers with the first.
func TestRuntimeEventsNeedNoReceipt(t *testing.T) {
	now := time.Now().UTC()
	db, _ := itemDatabase(t, testManifest(importTestID, "events", "Events", now))
	seedRuntimeOwner(t, db, importTestID, "runtime-1")
	before := len(receiptIDs(t, db))
	event := RuntimeSemanticEvent{ID: "runtime-1:new", RuntimeID: "runtime-1", WorkItemID: importTestID, Type: "tool.started", Timestamp: now}
	first, err := IngestRuntimeEvent(t.Context(), db, event)
	if err != nil {
		t.Fatal(err)
	}
	if after := len(receiptIDs(t, db)); after != before {
		t.Fatalf("a runtime event stored a receipt: %v", receiptIDs(t, db))
	}
	legacyRuntimeReceipts(t, db, 1, now)
	prune(t, db, now, 0, 1)
	again, err := IngestRuntimeEvent(t.Context(), db, event)
	if err != nil || !again.Duplicate || again.Sequence != first.Sequence || again.ItemRevision != first.ItemRevision {
		t.Fatalf("repeated event: %+v %v, first %+v", again, err, first)
	}
	event.ID = "runtime-1:event-00000"
	if again, err := IngestRuntimeEvent(t.Context(), db, event); err != nil || !again.Duplicate {
		t.Fatalf("repeated event of an earlier build: %+v %v", again, err)
	}
	// An ID some other command's event has is not a repetition.
	if _, err := db.Commit(Command{ID: "other", ProtocolVersion: ProtocolVersion, Type: "x"}, []PendingEvent{{ID: "taken", Type: "x", Timestamp: now}}, nil); err != nil {
		t.Fatal(err)
	}
	event.ID = "taken"
	if _, err := IngestRuntimeEvent(t.Context(), db, event); !errors.Is(err, errDuplicateEvent) {
		t.Fatalf("an event took another's ID: %v", err)
	}
}

// endingContext ends after its error was asked for a number of times.
type endingContext struct {
	context.Context
	left int
}

func (c *endingContext) Err() error {
	if c.left--; c.left < 0 {
		return context.Canceled
	}
	return nil
}

func TestPruningInterruptedByARestartContinues(t *testing.T) {
	now := time.Now().UTC()
	db, root := itemDatabase(t, testManifest(importTestID, "restart", "Restart", now))
	const total = 3*pruneBatch + 1
	legacyRuntimeReceipts(t, db, total, now)
	removed, err := db.PruneReceipts(&endingContext{Context: t.Context(), left: 2}, now, testRetention)
	if !errors.Is(err, context.Canceled) || removed != 2*pruneBatch {
		t.Fatalf("interrupted run removed %d: %v", removed, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	prune(t, db, now, testRetention, total-removed)
	if events, err := db.ListItemEvents(importTestID); err != nil || len(events) < total {
		t.Fatalf("pruning lost history: %d events, %v", len(events), err)
	}
}

// A server prunes a database from before the change on its own, and says
// what fills it.
func TestServerPrunesAnEarlierBuildsDatabase(t *testing.T) {
	root, runtimeDir := t.TempDir(), testutil.ShortTempDir(t)
	now := time.Now().UTC()
	seedItems(t, root, testManifest(importTestID, "earlier", "Earlier", now))
	db, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	legacyRuntimeReceipts(t, db, 20, now)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	server, err := NewServerAt(ServerConfig{Paths: xdg.Paths{DataRoot: root, DataRuntimeRoot: runtimeDir, DataStateRoot: t.TempDir()}, Socket: runtimeDir + "/d.sock", ReceiptRetention: testRetention})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(t.Context()) }()
	defer func() { server.Close(); <-served }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		usage, err := server.Database().Usage()
		if err != nil {
			t.Fatal(err)
		}
		left := len(receiptIDs(t, server.Database()))
		if left == 0 && len(usage.Contents) > 0 && usage.Contents[0].Name != "command receipts" && usage.SizeBytes > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d receipts left, usage %+v", left, usage)
		}
	}
}

func TestMeasureContents(t *testing.T) {
	now := time.Now().UTC()
	db, _ := itemDatabase(t, testManifest(importTestID, "measure", "Measure", now))
	legacyRuntimeReceipts(t, db, measureChunk+1, now)
	if usage, err := db.Usage(); err != nil || len(usage.Contents) != 0 || usage.SizeBytes == 0 {
		t.Fatalf("before measuring: %+v %v", usage, err)
	}
	if err := db.MeasureContents(t.Context()); err != nil {
		t.Fatal(err)
	}
	usage, _ := db.Usage()
	entries := map[string]uint64{}
	for _, content := range usage.Contents {
		entries[content.Name] = content.Entries
	}
	// The seeding import is one event; its projection is a nested bucket.
	if entries["command receipts"] != measureChunk+1 || entries["event history"] != measureChunk+2 || entries["event IDs"] != measureChunk+2 || entries["projections"] != 1 {
		t.Fatalf("contents: %+v", usage.Contents)
	}
}

// Old runtime events and their IDs go; everything else in the history, and
// recent runtime events, stay.
func TestPruneRuntimeEventsKeepsTheRestOfTheHistory(t *testing.T) {
	now := time.Now().UTC()
	db, _ := itemDatabase(t, testManifest(importTestID, "history", "History", now.Add(-30*24*time.Hour)))
	kept, err := db.ListItemEvents(importTestID)
	if err != nil || len(kept) == 0 {
		t.Fatalf("history before: %v %v", kept, err)
	}
	const old = 2*pruneBatch + 3
	legacyRuntimeReceipts(t, db, old, now.Add(-testRetention-time.Hour))
	seedRuntimeOwner(t, db, importTestID, "runtime-1")
	recent := RuntimeSemanticEvent{ID: "runtime-1:recent", RuntimeID: "runtime-1", WorkItemID: importTestID, Type: "tool.started", Timestamp: now}
	if _, err := IngestRuntimeEvent(t.Context(), db, recent); err != nil {
		t.Fatal(err)
	}
	pruneEvents := func(at time.Time, retention time.Duration, want int) {
		t.Helper()
		if removed, err := db.PruneRuntimeEvents(t.Context(), at, retention); err != nil || removed != want {
			t.Fatalf("pruned %d events (%v), want %d", removed, err, want)
		}
	}
	pruneEvents(now, 0, 0)
	pruneEvents(now, testRetention, old)
	pruneEvents(now, testRetention, 0)
	if db.EventExists("runtime-1:event-00000") || !db.EventExists(recent.ID) {
		t.Fatal("the IDs of pruned events do not follow the events")
	}
	events, err := db.ListItemEvents(importTestID)
	if err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	for _, event := range events {
		left[event.ID] = true
	}
	for _, event := range kept {
		if !left[event.ID] {
			t.Fatalf("pruning removed %s", event.Type)
		}
	}
	// The next run, resuming where this one stopped, removes the one that
	// was recent.
	pruneEvents(now.Add(testRetention+time.Hour), testRetention, 1)
	if latest, err := db.LatestSequence(); err != nil || latest < events[len(events)-1].Sequence {
		t.Fatalf("latest sequence %d: %v", latest, err)
	}
}

func TestPruneRuntimeEventsInterruptedContinues(t *testing.T) {
	now := time.Now().UTC()
	db, _ := itemDatabase(t, testManifest(importTestID, "restart", "Restart", now))
	const total = 3*pruneBatch + 1
	legacyRuntimeReceipts(t, db, total, now.Add(-testRetention-time.Hour))
	removed, err := db.PruneRuntimeEvents(&endingContext{Context: t.Context(), left: 2}, now, testRetention)
	if !errors.Is(err, context.Canceled) || removed == 0 {
		t.Fatalf("interrupted run removed %d: %v", removed, err)
	}
	if rest, err := db.PruneRuntimeEvents(t.Context(), now, testRetention); err != nil || removed+rest != total {
		t.Fatalf("removed %d, then %d of %d: %v", removed, rest, total, err)
	}
}
