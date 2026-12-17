package coordinator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	processpkg "github.com/regb/workitem/internal/process"
	bolt "go.etcd.io/bbolt"
)

// writeTransactions is bbolt's transaction ID, which every committed write
// transaction advances, empty ones included.
func writeTransactions(t *testing.T, db *Database) int {
	t.Helper()
	var id int
	if err := db.db.View(func(tx *bolt.Tx) error { id = tx.ID(); return nil }); err != nil {
		t.Fatal(err)
	}
	return id
}

// Reconciliation runs every two seconds over every active item. A pass that
// learns nothing new must not write; readers still see that it confirmed the
// observation.
func TestReconcileStoresOnlyChangedObservations(t *testing.T) {
	itemID, now := importTestID, time.Now().UTC()
	manifest := testManifest(itemID, "quiet", "Quiet", now)
	manifest.PrimaryConversation = &model.Conversation{Driver: "pi", ID: "session-1", Locator: "sessions/pi/session-1.jsonl"}
	db, root := itemDatabase(t, manifest)
	processInfo, err := processpkg.New().Info(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	runtime := model.AgentRuntime{ID: "runtime-test", WorkItemID: itemID, State: model.AgentRuntimeRunning, HostPID: os.Getpid(), HostProcessGroup: processInfo.PGRP, HostStartTime: processInfo.StartTime, StartedAt: now, UpdatedAt: now}
	index := ConversationIndex{WorkItemID: itemID, ConversationID: "session-1", Source: "items/" + itemID + "/sessions/pi/session-1.jsonl", ObservedAt: now, InferredTurnState: "idle", LastTurnActivity: &ConversationEventFact{Timestamp: now.Add(-time.Second), Role: "assistant", Terminal: true}}
	put := func(projection string, value any) {
		t.Helper()
		encoded, _ := json.Marshal(value)
		if err := db.UpdateProjections([]ProjectionUpdate{{Projection: projection, Key: itemID, Value: encoded}}); err != nil {
			t.Fatal(err)
		}
	}
	stored := func() AgentObservation {
		t.Helper()
		var observation AgentObservation
		if found, err := db.ReadProjection(AgentObservationProjection, itemID, &observation); err != nil || !found {
			t.Fatalf("found=%v err=%v", found, err)
		}
		return observation
	}
	put(ConversationProjection, index)
	put(RuntimeOwnershipProjection, runtime)
	observer := NewExternalObserver(db, root)
	ctx := context.Background()
	if err := observer.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	first := stored()
	if first.Status != "idle" || first.Worktree == nil {
		t.Fatalf("first=%+v", first)
	}

	before := writeTransactions(t, db)
	time.Sleep(10 * time.Millisecond)
	if err := observer.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if err := observer.ReconcileRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	if err := observer.ReconcileActionability(ctx); err != nil {
		t.Fatal(err)
	}
	if after := writeTransactions(t, db); after != before {
		t.Fatalf("unchanged passes wrote %d transactions", after-before)
	}
	if again := stored(); !again.ObservedAt.Equal(first.ObservedAt) {
		t.Fatalf("stored observation was rewritten: %v -> %v", first.ObservedAt, again.ObservedAt)
	}
	var confirmed AgentObservation
	if found, err := db.AgentObservation(itemID, &confirmed); err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if !confirmed.ObservedAt.After(first.ObservedAt) || !confirmed.WorktreeObservedAt.After(first.WorktreeObservedAt) {
		t.Fatalf("read did not carry the confirmed times: stored=%v/%v read=%v/%v", first.ObservedAt, first.WorktreeObservedAt, confirmed.ObservedAt, confirmed.WorktreeObservedAt)
	}

	// A change is stored, with the time of the pass that saw it.
	promptAt := now.Add(time.Second)
	index.InferredTurnState = "incomplete"
	index.LastTurnActivity = &ConversationEventFact{Timestamp: promptAt, Role: "user"}
	put(ConversationProjection, index)
	before = writeTransactions(t, db)
	if err := observer.ReconcileRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	if after := writeTransactions(t, db); after != before+1 {
		t.Fatalf("a changed observation took %d write transactions", after-before)
	}
	changed := stored()
	if changed.Status != "busy" || !changed.ObservedAt.After(confirmed.ObservedAt) || !changed.WorktreeObservedAt.Equal(confirmed.WorktreeObservedAt) {
		t.Fatalf("changed=%+v", changed)
	}

	// Closing the item drops what the clock remembered for it.
	closed := manifest
	closed.State = model.StateClosed
	put(ManifestProjection, closed)
	if err := observer.ReconcileRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	db.observations.mu.Lock()
	remembered := len(db.observations.confirmed)
	db.observations.mu.Unlock()
	if remembered != 0 {
		t.Fatalf("clock kept %d closed items", remembered)
	}
}

// The blocker sweep runs every five seconds. Only a sweep that clears a
// blocker may open a write transaction.
func TestSweepBlockersWritesOnlyWhenABlockerIsDue(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	db, _ := itemDatabase(t, testManifest(importTestID, "snoozed", "Snoozed", now))
	until := now.Add(time.Hour)
	if _, err := runCommand(t, db, ManifestCommand{ID: "snooze", Type: CommandBlockerAdd, ItemID: importTestID, Blockers: []model.Blocker{{Kind: model.BlockerTime, Until: &until}}, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	before := writeTransactions(t, db)
	if cleared, err := db.SweepBlockers(now.Add(time.Minute)); err != nil || cleared != 0 {
		t.Fatalf("cleared=%d err=%v", cleared, err)
	}
	if after := writeTransactions(t, db); after != before {
		t.Fatalf("a sweep with nothing due wrote %d transactions", after-before)
	}
	if cleared, err := db.SweepBlockers(until.Add(time.Second)); err != nil || cleared != 1 {
		t.Fatalf("cleared=%d err=%v", cleared, err)
	}
	if after := writeTransactions(t, db); after != before+1 {
		t.Fatalf("a due sweep took %d write transactions", after-before)
	}
	if causes := clearedCauses(t, db, importTestID); len(causes) != 1 {
		t.Fatalf("causes=%+v", causes)
	}
}

// The background import reads only active items' conversations on each tick,
// and the others on the periodic full pass.
func TestActiveConversationImportSkipsOtherItems(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Microsecond)
	line, _ := json.Marshal(map[string]any{"type": "message", "timestamp": at.Format(time.RFC3339Nano), "message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": "x"}}}})
	shelvedID := "01KZYHGDCECSFS4BJ2SNTQP49W"
	active := testManifest(importTestID, "active", "Active", at)
	shelved := testManifest(shelvedID, "shelved", "Shelved", at)
	shelved.State = model.StateBacklog
	plain := testManifest("01KZYHGDCECSFS4BJ2SNTQP49X", "plain", "No conversation", at)
	var paths []string
	for _, manifest := range []*model.Manifest{&active, &shelved} {
		relative := filepath.Join("sessions", "pi", testSessionID+".jsonl")
		manifest.PrimaryConversation = &model.Conversation{Driver: "pi", ID: testSessionID, Locator: relative}
		paths = append(paths, filepath.Join("items", manifest.ID, relative))
	}
	db, root := itemDatabase(t, active, shelved, plain)
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(path)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	indexed := func(itemID string) bool {
		t.Helper()
		found, err := db.ReadProjection(ConversationProjection, itemID, &ConversationIndex{})
		if err != nil {
			t.Fatal(err)
		}
		return found
	}

	ctx := context.Background()
	report, err := importConversations(ctx, db, root, importOptions{activeOnly: true}, testConversationDecoders, noLock{})
	if err != nil || len(report.Warnings) != 0 || report.FilesSeen != 1 || report.FilesImported != 1 {
		t.Fatalf("active-only import: report=%+v err=%v", report, err)
	}
	if !indexed(importTestID) || indexed(shelvedID) {
		t.Fatalf("active-only import indexed active=%v shelved=%v", indexed(importTestID), indexed(shelvedID))
	}
	report, err = importConversations(ctx, db, root, importOptions{}, testConversationDecoders, noLock{})
	if err != nil || len(report.Warnings) != 0 || report.FilesSeen != 2 || report.EntriesScanned != 1 {
		t.Fatalf("full import: report=%+v err=%v", report, err)
	}
	if !indexed(shelvedID) {
		t.Fatal("full import did not index the shelved item's conversation")
	}
}

// An import leaves a conversation file unopened while it keeps the size and
// modification time the last import recorded.
func TestConversationImportSkipsUnchangedFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens unreadable files")
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	line := func(offset time.Duration, role string) []byte {
		encoded, _ := json.Marshal(map[string]any{"type": "message", "timestamp": at.Add(offset).Format(time.RFC3339Nano), "message": map[string]any{"role": role, "stopReason": "stop", "content": []map[string]any{{"type": "text", "text": "x"}}}})
		return append(encoded, '\n')
	}
	db, root, path, _ := conversationFixture(t, "pi", line(0, "user"))
	ctx := context.Background()
	if report, err := ImportConversations(ctx, db, root, testConversationDecoders); err != nil || report.EntriesScanned != 1 {
		t.Fatalf("report=%+v err=%v", report, err)
	}
	// An unreadable file proves the next import did not open it.
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	before := writeTransactions(t, db)
	report, err := ImportConversations(ctx, db, root, testConversationDecoders)
	if err != nil || len(report.Warnings) != 0 || report.BytesRead != 0 {
		t.Fatalf("unchanged file was read: report=%+v err=%v", report, err)
	}
	if after := writeTransactions(t, db); after != before {
		t.Fatalf("unchanged import wrote %d transactions", after-before)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(line(time.Second, "assistant")); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if report, err := ImportConversations(ctx, db, root, testConversationDecoders); err != nil || report.EntriesScanned != 1 {
		t.Fatalf("appended record was not imported: report=%+v err=%v", report, err)
	}
	var index ConversationIndex
	if found, err := db.ReadProjection(ConversationProjection, importTestID, &index); err != nil || !found || index.InferredTurnState != "idle" {
		t.Fatalf("index=%+v found=%v err=%v", index, found, err)
	}
}
