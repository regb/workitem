package daemonapi_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/coordinator"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestTimedFollowUpAfterSameTurnActivity(t *testing.T) {
	for _, tc := range []struct {
		name        string
		offline     bool
		laterPrompt bool
	}{
		{name: "running agent"},
		{name: "offline agent", offline: true},
		{name: "new prompt after expiry", laterPrompt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := apitest.New(t, apitest.WithAgents())
			item, _ := startedAgent(t, f)
			db := f.Core().Database()
			const requestID = "original-prompt"
			const wake = "Time to check again"
			call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item, Text: "Set a wait", ClientMessageId: requestID})
			apitest.WaitHistory(t, f.Clients, item, 2)
			original := apitest.WaitIdle(t, f.Clients, item)
			_, runtime := f.AgentClients(t, item)
			until := time.Now().Add(time.Hour)
			blocker := call(t, f.Clients.Items.AddBlocker, &v1.AddBlockerRequest{ItemId: item, Kind: v1.BlockerKind_BLOCKER_KIND_TIME, Until: timestamppb.New(until), FollowUp: wake}).Blocker
			// The operator has not sent another prompt. Only the original
			// turn's work, settlement and a delayed save report follow the wait.
			for i, event := range []coordinator.RuntimeSemanticEvent{
				{Type: agent.EventToolStarted, ToolName: "exec_command"},
				{Type: agent.EventToolCompleted, ToolName: "exec_command"},
				{Type: agent.EventAgentSettled, Outcome: "completed", Readiness: "ready"},
				{Type: agent.EventPromptSaved, NativeIDs: []string{"late-native-id"}},
			} {
				event.ID = "timed-follow-up-" + strconv.Itoa(i)
				event.WorkItemID, event.RuntimeID, event.RequestID = item, runtime.ID, requestID
				event.Timestamp = blocker.CreatedAt.AsTime().Add(time.Duration(i+1) * time.Nanosecond)
				if _, err := f.Core().LocalClient().IngestRuntimeEvent(t.Context(), event); err != nil {
					t.Fatal(err)
				}
			}
			// Explicitly mark the response unread first, so MarkRead
			// records a receipt even if the dashboard already saw it.
			call(t, f.Clients.Items.MarkRead, &v1.MarkReadRequest{ItemId: item, Unread: true})
			call(t, f.Clients.Items.MarkRead, &v1.MarkReadRequest{ItemId: item})
			read, err := db.AttentionActivity(item)
			if err != nil || read.Activity.LastReadAt == nil || !read.Activity.LastReadAt.After(blocker.CreatedAt.AsTime()) {
				t.Fatalf("expected a read receipt after settlement: %+v (%v)", read.Activity, err)
			}

			if tc.offline {
				call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item})
			}
			if tc.laterPrompt {
				// Hold dispatch, even if the background loop runs before
				// this test's explicit pass.
				call(t, f.Clients.Items.AddBlocker, &v1.AddBlockerRequest{ItemId: item, Kind: v1.BlockerKind_BLOCKER_KIND_EXTERNAL, Event: "hold dispatch"})
			}
			if n, err := db.SweepBlockers(until); err != nil || n != 1 {
				t.Fatalf("expiry: cleared %d, err %v", n, err)
			}
			if got := agentsItem(t, f, item).Item.FollowUps; len(got) != 1 || got[0].Id != blocker.Id {
				t.Fatalf("expiry did not arm the follow-up: %v", got)
			}
			wantOutcome, wantPrompt := "follow_up.sent", wake
			if tc.laterPrompt {
				f.API().RunBlockers(until)
				if got := agentsItem(t, f, item).Item.FollowUps; len(got) != 1 {
					t.Fatalf("follow-up did not wait for the external blocker: %v", got)
				}
				wantOutcome, wantPrompt = "follow_up.dropped", "New instructions"
				send(t, f, item, wantPrompt)
				call(t, f.Clients.Items.ClearBlocker, &v1.ClearBlockerRequest{ItemId: item, ClearAll: true})
			}
			f.API().RunBlockers(until)
			f.API().RunBlockers(until)
			events, err := db.ListItemEvents(item)
			if err != nil {
				t.Fatal(err)
			}
			outcomes := 0
			for _, event := range events {
				switch event.Type {
				case "follow_up.sent", "follow_up.dropped":
					outcomes++
					if event.Type != wantOutcome {
						t.Fatalf("got %s, want %s: %s", event.Type, wantOutcome, event.Payload)
					}
					if tc.laterPrompt {
						var data map[string]any
						if err := json.Unmarshal(event.Payload, &data); err != nil || data["reason"] != "the item was prompted after the blocker was set" {
							t.Fatalf("drop reason: %s (%v)", event.Payload, err)
						}
					}
				}
			}
			if outcomes != 1 {
				t.Fatalf("got %d follow-up outcomes, want 1", outcomes)
			}
			apitest.WaitHistory(t, f.Clients, item, 4)
			current := apitest.WaitIdle(t, f.Clients, item)
			if tc.offline && (!current.Online || current.Generation <= original.Generation) {
				t.Fatalf("the follow-up did not start a new runtime: %v", current)
			}
			messages := call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item}).Messages
			if len(messages) != 4 || messageText(messages[2]) != wantPrompt {
				t.Fatalf("expected one new prompt %q; history: %v", wantPrompt, messages)
			}
		})
	}
}
