package daemonapi_test

import (
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// userPrompts are the texts of item's user messages, oldest first.
func userPrompts(t testing.TB, f *apitest.Fixture, item string) []string {
	t.Helper()
	var out []string
	for _, message := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item}).Messages {
		if message.Role == v1.MessageRole_MESSAGE_ROLE_USER {
			out = append(out, messageText(message))
		}
	}
	return out
}

func queuedIDs(t testing.TB, f *apitest.Fixture, item string) []string {
	t.Helper()
	var out []string
	for _, queued := range agentsGet(t, f, item).Queued {
		out = append(out, queued.ClientMessageId)
	}
	return out
}

// A follow-up sent while the agent works is held by the daemon until the
// turn ends: it can be withdrawn until then, the others are delivered in
// order, each in its own turn, and one held while the agent is stopped
// reaches it once it runs again.
func TestQueuedFollowUps(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	item, _ := startedAgent(t, f)
	followUp := func(id, text string) *v1.SendMessageResponse {
		t.Helper()
		return call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item, Text: text, Delivery: v1.Delivery_DELIVERY_FOLLOW_UP, ClientMessageId: id})
	}

	t.Run("withdraw before delivery, order of the rest", func(t *testing.T) {
		call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item, Text: "hold on", Delivery: v1.Delivery_DELIVERY_PROMPT})
		eventually(t, "a busy agent", func() bool { return agentsGet(t, f, item).Status == v1.AgentStatus_AGENT_STATUS_BUSY })
		for _, m := range [][2]string{{"q1", "first"}, {"q2", "second"}, {"q3", "third"}} {
			if !followUp(m[0], m[1]).Queued {
				t.Fatalf("follow-up %s was not held", m[0])
			}
		}
		// A retry is held once.
		if !followUp("q1", "first").Queued {
			t.Fatal("a retried follow-up is not reported held")
		}
		if ids := queuedIDs(t, f, item); !slices.Equal(ids, []string{"q1", "q2", "q3"}) {
			t.Fatalf("held follow-ups: %v", ids)
		}
		call(t, f.Clients.Agents.WithdrawMessage, &v1.WithdrawMessageRequest{ItemId: item, ClientMessageId: "q2"})
		refused(t, connect.CodeNotFound, f.Clients.Agents.WithdrawMessage, &v1.WithdrawMessageRequest{ItemId: item, ClientMessageId: "q2"})
		refused(t, connect.CodeInvalidArgument, f.Clients.Agents.WithdrawMessage, &v1.WithdrawMessageRequest{ItemId: item})
		if ids := queuedIDs(t, f, item); !slices.Equal(ids, []string{"q1", "q3"}) {
			t.Fatalf("held follow-ups after withdrawing q2: %v", ids)
		}
		withdrawn := false
		for _, event := range call(t, f.Clients.Items.ListItemEvents, &v1.ListItemEventsRequest{ItemId: item, PageSize: 500}).Events {
			if event.Type == "message.withdrawn" && event.Actor == "user:operator" && strings.Contains(event.PayloadJson, `"message_id":"q2"`) {
				withdrawn = true
			}
		}
		if !withdrawn {
			t.Fatal("no message.withdrawn event naming its actor")
		}
		// Still nothing reached the agent.
		if prompts := userPrompts(t, f, item); prompts[len(prompts)-1] != "hold on" {
			t.Fatalf("a held follow-up reached the agent during its turn: %v", prompts)
		}
		call(t, f.Clients.Agents.AbortTurn, &v1.AbortTurnRequest{ItemId: item})
		eventually(t, "the held follow-ups delivered", func() bool {
			return len(queuedIDs(t, f, item)) == 0 && messageText(agentsLast(t, f, item)) == "Echo: third"
		})
		prompts := userPrompts(t, f, item)
		if got := prompts[len(prompts)-3:]; !slices.Equal(got, []string{"hold on", "first", "third"}) {
			t.Fatalf("delivered prompts: %v", prompts)
		}
		apitest.WaitIdle(t, f.Clients, item)
	})

	t.Run("withdraw after delivery is refused", func(t *testing.T) {
		err := refused(t, connect.CodeFailedPrecondition, f.Clients.Agents.WithdrawMessage, &v1.WithdrawMessageRequest{ItemId: item, ClientMessageId: "q1"})
		if !strings.Contains(err.Error(), "already took") {
			t.Fatalf("refusal: %v", err)
		}
		// A follow-up to an idle agent, with nothing held, goes straight to it.
		if followUp("idle", "at once").Queued {
			t.Fatal("a follow-up to an idle agent was held")
		}
		eventually(t, "the direct follow-up", func() bool { return messageText(agentsLast(t, f, item)) == "Echo: at once" })
		refused(t, connect.CodeFailedPrecondition, f.Clients.Agents.WithdrawMessage, &v1.WithdrawMessageRequest{ItemId: item, ClientMessageId: "idle"})
		apitest.WaitIdle(t, f.Clients, item)
	})

	t.Run("held while stopped, delivered once it runs again", func(t *testing.T) {
		call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item, Text: "hold again", Delivery: v1.Delivery_DELIVERY_PROMPT})
		eventually(t, "a busy agent", func() bool { return agentsGet(t, f, item).Status == v1.AgentStatus_AGENT_STATUS_BUSY })
		if !followUp("q4", "after the restart").Queued {
			t.Fatal("follow-up was not held")
		}
		call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item, Force: true})
		if agent := agentsGet(t, f, item); agent.Online || len(agent.Queued) != 1 {
			t.Fatalf("stopped agent: online %v, held %v", agent.Online, agent.Queued)
		}
		startAgent(t, f, item)
		eventually(t, "the held follow-up delivered after the start", func() bool {
			return len(queuedIDs(t, f, item)) == 0 && messageText(agentsLast(t, f, item)) == "Echo: after the restart"
		})
		apitest.WaitIdle(t, f.Clients, item)
		count := 0
		for _, prompt := range userPrompts(t, f, item) {
			if prompt == "after the restart" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("the held follow-up was delivered %d times", count)
		}
	})
}
