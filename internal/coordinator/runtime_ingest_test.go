package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/model"
)

func TestLiveRuntimeEventImmediatelyUpdatesActionability(t *testing.T) {
	now := time.Now().UTC()
	manifest := model.NewManifest(importTestID, "live", "Live", nil, false, now, model.Repository{}, model.Checkout{})
	manifest.State = model.StateActive
	db, _ := itemDatabase(t, manifest)
	seedRuntimeOwner(t, db, importTestID, "runtime-1")
	started := RuntimeSemanticEvent{ID: "runtime-1:event-1", RuntimeID: "runtime-1", WorkItemID: importTestID, Type: "turn.started", Timestamp: now.Add(time.Second), RequestID: "request-1"}
	result, err := IngestRuntimeEvent(context.Background(), db, started)
	if err != nil || result.Duplicate {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	var projected AgentObservation
	if found, err := db.ReadProjection(AgentObservationProjection, importTestID, &projected); err != nil || !found || projected.Status != "busy" || projected.TurnState != "incomplete" {
		t.Fatalf("projected=%+v found=%v err=%v", projected, found, err)
	}
	var activity RuntimeActivity
	if found, err := db.ReadProjection(RuntimeActivityProjection, importTestID, &activity); err != nil || !found || activity.TurnState != "busy" || activity.Source != "daemon.runtime.live" {
		t.Fatalf("activity=%+v found=%v err=%v", activity, found, err)
	}
	duplicate, err := IngestRuntimeEvent(context.Background(), db, started)
	if err != nil || !duplicate.Duplicate || duplicate.ItemRevision != result.ItemRevision {
		t.Fatalf("duplicate=%+v err=%v", duplicate, err)
	}

	settled := RuntimeSemanticEvent{ID: "runtime-1:event-2", RuntimeID: "runtime-1", WorkItemID: importTestID, Type: "agent.settled", Timestamp: now.Add(2 * time.Second), Outcome: "completed"}
	if _, err := IngestRuntimeEvent(context.Background(), db, settled); err != nil {
		t.Fatal(err)
	}
	_, _ = db.ReadProjection(AgentObservationProjection, importTestID, &projected)
	if projected.Status != "idle" || projected.TurnState != "idle" {
		t.Fatalf("settled projection=%+v", projected)
	}
	if _, err := IngestRuntimeEvent(context.Background(), db, RuntimeSemanticEvent{ID: "runtime-1:event-3", RuntimeID: "runtime-1", WorkItemID: importTestID, Type: "message.delta", Timestamp: now}); err == nil {
		t.Fatal("expected verbose delta rejection")
	}
}

func TestRuntimeReadyFromNewOwnerResetsPreviousBusyState(t *testing.T) {
	now := time.Now().UTC()
	manifest := model.NewManifest(importTestID, "handoff", "Handoff", nil, false, now, model.Repository{}, model.Checkout{})
	manifest.State = model.StateActive
	db, _ := itemDatabase(t, manifest)
	seedRuntimeOwner(t, db, importTestID, "runtime-old")
	if _, err := IngestRuntimeEvent(context.Background(), db, RuntimeSemanticEvent{ID: "runtime-old:event-1", RuntimeID: "runtime-old", WorkItemID: importTestID, Type: "turn.started", Timestamp: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	seedRuntimeOwner(t, db, importTestID, "runtime-new")
	if _, err := IngestRuntimeEvent(context.Background(), db, RuntimeSemanticEvent{ID: "runtime-new:event-1", RuntimeID: "runtime-new", WorkItemID: importTestID, Type: "runtime.ready", Timestamp: now.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	var activity RuntimeActivity
	if found, err := db.ReadProjection(RuntimeActivityProjection, importTestID, &activity); err != nil || !found {
		t.Fatalf("activity found=%v err=%v", found, err)
	}
	if activity.RuntimeID != "runtime-new" || activity.TurnState != "idle" || activity.LastRequestedAt != nil {
		t.Fatalf("new runtime inherited stale activity: %+v", activity)
	}
	var observation AgentObservation
	if found, err := db.ReadProjection(AgentObservationProjection, importTestID, &observation); err != nil || !found {
		t.Fatalf("observation found=%v err=%v", found, err)
	}
	if observation.Status != "idle" || observation.TurnState != "idle" || observation.Reason != "runtime is ready" {
		t.Fatalf("new runtime inherited stale observation: %+v", observation)
	}
	_, err := IngestRuntimeEvent(context.Background(), db, RuntimeSemanticEvent{ID: "runtime-old:event-2", RuntimeID: "runtime-old", WorkItemID: importTestID, Type: "turn.started", Timestamp: now.Add(3 * time.Second)})
	var mismatch *RuntimeOwnerMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("superseded runtime event error = %v", err)
	}
}

// Setting changes and accepted aborts settle commands without being work.
func TestSettingOutcomesLeaveAgentStatusUnchanged(t *testing.T) {
	now := time.Now().UTC()
	manifest := model.NewManifest(importTestID, "settings", "Settings", nil, false, now, model.Repository{}, model.Checkout{})
	manifest.State = model.StateActive
	db, _ := itemDatabase(t, manifest)
	seedRuntimeOwner(t, db, importTestID, "runtime-1")
	events := []RuntimeSemanticEvent{
		{ID: "runtime-1:ready", Type: agent.EventRuntimeReady, Timestamp: now.Add(time.Second)},
		{ID: "runtime-1:model", Type: agent.EventCommandAccepted, CommandID: "model", Timestamp: now.Add(2 * time.Second), DeliveryState: "confirmed", ReasonCode: agent.ReasonSettingApplied},
		{ID: "runtime-1:bad", Type: agent.EventCommandRejected, CommandID: "bad", Timestamp: now.Add(3 * time.Second), Failed: true, ReasonCode: agent.ReasonSettingRejected},
		// A stopped turn settles, and the abort's acceptance can follow it.
		{ID: "runtime-1:settled", Type: agent.EventAgentSettled, Timestamp: now.Add(4 * time.Second), Outcome: "completed"},
		{ID: "runtime-1:abort", Type: agent.EventCommandAccepted, CommandID: "abort", Timestamp: now.Add(5 * time.Second), DeliveryState: "confirmed", ReasonCode: agent.ReasonAbortAccepted},
	}
	for _, event := range events {
		event.RuntimeID, event.WorkItemID = "runtime-1", importTestID
		if _, err := IngestRuntimeEvent(context.Background(), db, event); err != nil {
			t.Fatal(err)
		}
		var observation AgentObservation
		if _, err := db.ReadProjection(AgentObservationProjection, importTestID, &observation); err != nil {
			t.Fatal(err)
		}
		if observation.Status != "idle" {
			t.Fatalf("after %s the agent is %q: %+v", event.ID, observation.Status, observation)
		}
	}
}

// Reported settings update the runtime record, are kept in the event history
// and survive a host snapshot of the same runtime; they are not agent work.
func TestReportedSettingsUpdateTheRuntimeRecord(t *testing.T) {
	now := time.Now().UTC()
	manifest := model.NewManifest(importTestID, "settings", "Settings", nil, false, now, model.Repository{}, model.Checkout{})
	manifest.State = model.StateActive
	db, _ := itemDatabase(t, manifest)
	seedRuntimeOwner(t, db, importTestID, "runtime-1")
	ingest := func(id string, settings map[string]string) error {
		_, err := IngestRuntimeEvent(context.Background(), db, RuntimeSemanticEvent{ID: id, RuntimeID: "runtime-1", WorkItemID: importTestID, Type: agent.EventSettingsChanged, Timestamp: now, Settings: settings})
		return err
	}
	if err := ingest("runtime-1:a", map[string]string{"model": "anthropic/opus", "reasoning": "high"}); err != nil {
		t.Fatal(err)
	}
	if err := ingest("runtime-1:b", map[string]string{"model": "anthropic/sonnet"}); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]map[string]string{"none": nil, "unknown": {"temperature": "1"}, "level": {"reasoning": "extreme"}, "newline": {"model": "a\nb"}} {
		var rejection *RuntimeEventRejection
		if err := ingest("runtime-1:"+name, bad); !errors.As(err, &rejection) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	var owner model.AgentRuntime
	if _, err := db.ReadProjection(RuntimeOwnershipProjection, importTestID, &owner); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"model": "anthropic/sonnet", "reasoning": "high"}; !reflect.DeepEqual(owner.Settings, want) {
		t.Fatalf("settings = %v, want %v", owner.Settings, want)
	}
	var observation AgentObservation
	if found, _ := db.ReadProjection(AgentObservationProjection, importTestID, &observation); found && observation.Status == "busy" {
		t.Fatalf("settings made the agent busy: %+v", observation)
	}

	// A host snapshot taken before the report does not erase it.
	snapshot := owner
	snapshot.Settings = nil
	raw, _ := json.Marshal(snapshot)
	current, _ := db.CanonicalManifest(importTestID)
	save := StoreCommand{ID: "snapshot", ProtocolVersion: ProtocolVersion, Operation: StoreAgentRuntimeSave, ItemID: importTestID, ExpectedRevision: &current.Revision, PayloadDigest: StorePayloadDigest(raw), CreatedAt: time.Now().UTC()}
	if _, err := db.ExecuteStoreCommand(save, raw); err != nil {
		t.Fatal(err)
	}
	owner = model.AgentRuntime{}
	_, _ = db.ReadProjection(RuntimeOwnershipProjection, importTestID, &owner)
	if owner.Settings["model"] != "anthropic/sonnet" {
		t.Fatalf("snapshot erased reported settings: %v", owner.Settings)
	}
}

// A runtime host's own events change the runtime's record and the
// observation's copy of it, not the agent's status.
func TestHostEventsRecordConnectionAndEnd(t *testing.T) {
	now := time.Now().UTC()
	manifest := model.NewManifest(importTestID, "relayed", "Relayed", nil, false, now, model.Repository{}, model.Checkout{})
	manifest.State = model.StateActive
	db, _ := itemDatabase(t, manifest)
	seedRuntimeOwner(t, db, importTestID, "runtime-1")
	ingest := func(event RuntimeSemanticEvent) error {
		event.RuntimeID, event.WorkItemID = "runtime-1", importTestID
		_, err := IngestRuntimeEvent(context.Background(), db, event)
		return err
	}
	owner := func() (runtime model.AgentRuntime) {
		t.Helper()
		if found, err := db.ReadProjection(RuntimeOwnershipProjection, importTestID, &runtime); err != nil || !found {
			t.Fatal(found, err)
		}
		return runtime
	}
	if err := ingest(RuntimeSemanticEvent{ID: "e1", Type: "turn.started", Timestamp: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	lost := now.Add(2 * time.Second)
	if err := ingest(RuntimeSemanticEvent{ID: "e2", Type: EventRuntimeConnection, Timestamp: lost, Connection: model.ConnectionReconnecting, ConnectionLostAt: &lost}); err != nil {
		t.Fatal(err)
	}
	var seen AgentObservation
	_, _ = db.ReadProjection(AgentObservationProjection, importTestID, &seen)
	if got := owner(); got.Connection != model.ConnectionReconnecting || got.ConnectionLostAt == nil || !got.ConnectionLostAt.Equal(lost) || seen.Status != "busy" {
		t.Fatalf("lost: %+v, status %s", got, seen.Status)
	}
	if err := ingest(RuntimeSemanticEvent{ID: "e3", Type: EventRuntimeConnection, Timestamp: now.Add(3 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if got := owner(); got.Connection != "" || got.ConnectionLostAt != nil {
		t.Fatalf("back: %+v", got)
	}
	var rejected *RuntimeEventRejection
	if err := ingest(RuntimeSemanticEvent{ID: "e4", Type: EventRuntimeConnection, Timestamp: now, Connection: "elsewhere"}); !errors.As(err, &rejected) {
		t.Fatalf("invalid connection: %v", err)
	}
	if err := ingest(RuntimeSemanticEvent{ID: "e5", Type: EventRuntimeEnded, Timestamp: now, State: model.AgentRuntimeRunning}); !errors.As(err, &rejected) {
		t.Fatalf("invalid end: %v", err)
	}
	if err := ingest(RuntimeSemanticEvent{ID: "e6", Type: EventRuntimeEnded, Timestamp: now.Add(4 * time.Second), State: model.AgentRuntimeStopped, Problem: "the slot stopped the agent"}); err != nil {
		t.Fatal(err)
	}
	if got := owner(); got.State != model.AgentRuntimeStopped || got.StoppedAt == nil || got.HostPID != 0 || got.Problem != "the slot stopped the agent" {
		t.Fatalf("ended: %+v", got)
	}
	if err := ingest(RuntimeSemanticEvent{ID: "e7", Type: EventRuntimeConnection, Timestamp: now.Add(5 * time.Second), Connection: model.ConnectionReconnecting}); !errors.As(err, &rejected) {
		t.Fatalf("a connection after the end: %v", err)
	}
}
