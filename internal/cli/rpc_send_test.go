package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
	"github.com/regb/workitem/internal/apitransport"
)

// answeringAgent is seen busy once, then settled; its history has the
// message, and its reply only from the given read on (0 is never).
type answeringAgent struct {
	corev1connect.AgentServiceClient
	looks, reads, answeredAt int
}

func (a *answeringAgent) GetAgent(context.Context, *connect.Request[v1.GetAgentRequest]) (*connect.Response[v1.GetAgentResponse], error) {
	a.looks++
	status := v1.AgentStatus_AGENT_STATUS_IDLE
	if a.looks == 1 {
		status = v1.AgentStatus_AGENT_STATUS_BUSY
	}
	return connect.NewResponse(&v1.GetAgentResponse{Agent: &v1.Agent{Status: status}}), nil
}

func (a *answeringAgent) GetHistory(context.Context, *connect.Request[v1.GetHistoryRequest]) (*connect.Response[v1.GetHistoryResponse], error) {
	a.reads++
	text := func(text string) []*v1.Part { return []*v1.Part{{Kind: &v1.Part_Text{Text: text}}} }
	messages := []*v1.ConversationMessage{
		{Role: v1.MessageRole_MESSAGE_ROLE_ASSISTANT, Parts: text("an earlier reply")},
		{Role: v1.MessageRole_MESSAGE_ROLE_USER, ClientMessageId: "sent", Parts: text("question")},
	}
	if a.answeredAt > 0 && a.reads >= a.answeredAt {
		messages = append(messages, &v1.ConversationMessage{Role: v1.MessageRole_MESSAGE_ROLE_ASSISTANT, Parts: text("ok")})
	}
	return connect.NewResponse(&v1.GetHistoryResponse{Messages: messages}), nil
}

func TestAwaitAnswerAllowsHistoryToLagBehindTheSettledTurn(t *testing.T) {
	cfg := Config{API: &apitransport.Clients{Agents: &answeringAgent{answeredAt: 2}}}
	answer, err := awaitAnswer(t.Context(), cfg, "item", "sent", time.Minute)
	if err != nil || partsText(answer.Parts) != "ok" {
		t.Fatalf("answer %v, %v", answer, err)
	}
}

func TestAwaitAnswerReportsATurnWithoutAnswer(t *testing.T) {
	cfg := Config{API: &apitransport.Clients{Agents: &answeringAgent{}}}
	if answer, err := awaitAnswer(t.Context(), cfg, "item", "sent", time.Minute); err == nil || !strings.Contains(err.Error(), "settled without answering") {
		t.Fatalf("answer %v, %v", answer, err)
	}
}
