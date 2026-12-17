package app

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
)

// Only the ends of messages and turns wait for the conversation's copy: a
// busy turn's tool calls do not each cost a round trip to the slot.
func TestEventsThatFollowTheConversation(t *testing.T) {
	for _, test := range []struct {
		event driverprotocol.RuntimeEvent
		want  bool
	}{
		{driverprotocol.RuntimeEvent{Type: driverprotocol.EventAgentSettled}, true},
		{driverprotocol.RuntimeEvent{Type: driverprotocol.EventTurnEnded}, true},
		{driverprotocol.RuntimeEvent{Type: driverprotocol.EventMessageCompleted}, true},
		{driverprotocol.RuntimeEvent{Type: driverprotocol.EventRuntimeStatus, AgentState: "idle"}, true},
		{driverprotocol.RuntimeEvent{Type: driverprotocol.EventRuntimeStatus, AgentState: "failed"}, true},
		{driverprotocol.RuntimeEvent{Type: driverprotocol.EventRuntimeStatus, AgentState: "active"}, false},
		{driverprotocol.RuntimeEvent{Type: driverprotocol.EventRuntimeStatus, Readiness: "busy"}, false},
		{driverprotocol.RuntimeEvent{Type: driverprotocol.EventToolStarted}, false},
		{driverprotocol.RuntimeEvent{Type: driverprotocol.EventToolCompleted}, false},
	} {
		line, err := json.Marshal(test.event)
		if err != nil {
			t.Fatal(err)
		}
		sent := string(line) + "\nrest"
		start, event := readEvent(io.NopCloser(strings.NewReader(sent)))
		if string(start) != sent {
			t.Errorf("passed on %q, want %q", start, sent)
		}
		if got := followsConversation(event); got != test.want {
			t.Errorf("%s %q %q waits: %v, want %v", event.Type, event.AgentState, event.Readiness, got, test.want)
		}
	}
	// What is not an event is passed on as it came, for the host to refuse.
	if start, event := readEvent(io.NopCloser(strings.NewReader("not an event"))); string(start) != "not an event" || followsConversation(event) {
		t.Errorf("passed on %q", start)
	}
}
