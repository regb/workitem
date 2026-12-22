package app

import (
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
		if got := followsConversation(test.event); got != test.want {
			t.Errorf("%s %q %q waits: %v, want %v", test.event.Type, test.event.AgentState, test.event.Readiness, got, test.want)
		}
	}
}
