package coordinator

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/model"
)

// An agent whose driver first reports a message accepted and then refused is
// not at work: it once stayed busy for as long as its process lived, which
// also refused to stop it.
func TestARefusedMessageLeavesNoAgentBusy(t *testing.T) {
	for _, tt := range []struct {
		name, reason, delivery string
		working                bool
		first, want            string
	}{
		{"no login", "native_auth_failed", "not_sent", false, "problem", "problem"},
		{"another refusal", "native_command_rejected", "not_sent", false, "problem", "idle"},
		{"unknown delivery", "native_command_rejected", "uncertain", false, "problem", "busy"},
		{"during a turn", "native_auth_failed", "not_sent", true, "busy", "busy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now().UTC()
			m := model.NewManifest(importTestID, "refused", "Refused", nil, false, now, model.Repository{}, model.Checkout{})
			m.State = model.StateActive
			db, root := itemDatabase(t, m)
			seedRuntimeOwner(t, db, importTestID, "owner")
			sequence := 0
			emit := func(event RuntimeSemanticEvent) {
				t.Helper()
				sequence++
				event.ID, event.RuntimeID, event.WorkItemID = fmt.Sprintf("refused-%d", sequence), "owner", importTestID
				event.Timestamp = now.Add(time.Duration(sequence) * time.Millisecond)
				if _, err := IngestRuntimeEvent(context.Background(), db, event); err != nil {
					t.Fatal(err)
				}
			}
			if tt.working {
				emit(RuntimeSemanticEvent{Type: agent.EventAgentStarted})
			}
			emit(RuntimeSemanticEvent{Type: agent.EventCommandAccepted, RequestID: "first"})
			emit(RuntimeSemanticEvent{Type: agent.EventCommandRejected, RequestID: "first", Failed: true, ReasonCode: tt.reason, DeliveryState: tt.delivery})
			var seen AgentObservation
			if found, err := db.ReadProjection(AgentObservationProjection, importTestID, &seen); err != nil || !found || seen.Status != tt.first {
				t.Fatalf("after the refusal: %+v err=%v want=%s", seen, err, tt.first)
			}
			// The daemon's periodic check recomputes the status on its own.
			checked := AgentObservation{WorkItemID: importTestID, ProcessOnline: true}
			if err := NewExternalObserver(db, root).applyActionability(importTestID, &checked); err != nil || checked.Status != tt.want {
				t.Fatalf("after the periodic check: %+v err=%v want=%s", checked, err, tt.want)
			}
			// A message it does take clears the failure.
			emit(RuntimeSemanticEvent{Type: agent.EventAgentStarted})
			if db.ReadProjection(AgentObservationProjection, importTestID, &seen); seen.Status != "busy" {
				t.Fatalf("a later turn: %+v", seen)
			}
		})
	}
}
