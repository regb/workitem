package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/types/known/structpb"
)

// TestCodexDriverEndToEnd runs the bundled Codex driver against a fake
// `codex app-server`: prompts, wi's instructions and skills, live settings,
// questions, steering, cancel, a usage limit, and resuming the thread in a
// new runtime from the conversation wi keeps.
func TestCodexDriverEndToEnd(t *testing.T) {
	f := newBinaryFixture(t)
	ctx := context.Background()
	codex := apitest.Command(t, "./internal/apitest/codexappserver")
	callLog := filepath.Join(f.root, "codex-calls.log")
	accountHome := filepath.Join(f.root, "codex-home")
	if err := os.MkdirAll(accountHome, 0o700); err != nil {
		t.Fatal(err)
	}
	f.env = append(f.env, "CODEX_FAKE_LOG="+callLog, "CODEX_HOME="+accountHome)
	// The daemon launches drivers with its own environment: restart it.
	f.run("daemon", "stop")
	f.run("daemon", "start")

	profiles, err := f.clients.Profiles.ListAgentProfiles(ctx, connect.NewRequest(&v1.ListAgentProfilesRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	config, _ := structpb.NewStruct(map[string]any{"executable": codex})
	if _, err := f.clients.Profiles.PutAgentProfile(ctx, connect.NewRequest(&v1.PutAgentProfileRequest{Profile: &v1.AgentProfile{Name: "codex", Driver: "codex", Config: config}, ExpectedRevision: profiles.Msg.Revision})); err != nil {
		t.Fatal(err)
	}
	var repo v1.AddRepositoryResponse
	f.json(&repo, "repo", "add", "test", "--from", f.source, "--local")
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", repo.Repository.Id, "--title", "Codex", "--agent", "codex", "--start", "--agent-mode", "headless", "--prompt", "hello there")
	item := started.Item.Id

	history := func() []*v1.ConversationMessage {
		t.Helper()
		value, err := f.clients.Agents.GetHistory(ctx, connect.NewRequest(&v1.GetHistoryRequest{ItemId: item}))
		if err != nil {
			t.Fatal(err)
		}
		return value.Msg.Messages
	}
	lastReply := func() string {
		messages := history()
		if len(messages) == 0 || messages[len(messages)-1].Role != v1.MessageRole_MESSAGE_ROLE_ASSISTANT {
			return ""
		}
		return messageText(messages[len(messages)-1])
	}
	waitReply := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !strings.Contains(lastReply(), want); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("no reply %q; history %v", want, history())
			}
		}
	}
	agentState := func() *v1.Agent {
		value, err := f.clients.Agents.GetAgent(ctx, connect.NewRequest(&v1.GetAgentRequest{ItemId: item}))
		if err != nil {
			t.Fatal(err)
		}
		return value.Msg.Agent
	}
	send := func(text string, delivery v1.Delivery) {
		t.Helper()
		request := connect.NewRequest(&v1.SendMessageRequest{ItemId: item, Text: text, Delivery: delivery})
		request.Header().Set("Wi-Client-Kind", "cli")
		if _, err := f.clients.Agents.SendMessage(ctx, request); err != nil {
			t.Fatalf("send %q: %v", text, err)
		}
	}

	waitReply("Echo: hello there")
	f.idle(item)
	// The reply is one message in the order it was written: reasoning, the
	// command it ran, then the text after it.
	messages := history()
	reply := messages[len(messages)-1]
	if parts := reply.Parts; len(parts) != 3 ||
		parts[0].GetThought().GetText() != "Thinking about it." ||
		parts[1].GetTool().GetStatus() != v1.ToolCallStatus_TOOL_CALL_STATUS_COMPLETED || parts[1].GetTool().GetOutput() != "file contents" ||
		parts[2].GetText() != "Echo: hello there" {
		t.Fatalf("reply out of order: %v", reply)
	}
	if capabilities := agentState().Capabilities; capabilities == nil || !capabilities.Answer || !capabilities.Steering || len(capabilities.LiveSettings) != 2 {
		t.Fatalf("capabilities: %v", capabilities)
	}

	// A message sent with a client ID comes back in history marked with it.
	linkedRequest := connect.NewRequest(&v1.SendMessageRequest{ItemId: item, Text: "linked", Delivery: v1.Delivery_DELIVERY_PROMPT, ClientMessageId: "page-1"})
	linkedRequest.Header().Set("Wi-Client-Kind", "cli")
	if _, err := f.clients.Agents.SendMessage(ctx, linkedRequest); err != nil {
		t.Fatal(err)
	}
	waitReply("Echo: linked")
	f.idle(item)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		linked := ""
		for _, m := range history() {
			if m.Role == v1.MessageRole_MESSAGE_ROLE_USER && messageText(m) == "linked" {
				linked = m.ClientMessageId
			}
		}
		if linked == "page-1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sent message not linked in history: %q", linked)
		}
	}

	// wi's instructions reach Codex's developer instructions, and its skills
	// Codex's skill roots.
	send("system", v1.Delivery_DELIVERY_PROMPT)
	waitReply("System: ")
	if system := lastReply(); !strings.Contains(system, "belongs to a Wi work item") || !strings.HasSuffix(system, "\nSkills: wi") {
		t.Fatalf("system prompt addition: %q", system)
	}
	f.idle(item)

	// Model and reasoning change live, on Codex's efforts.
	f.run("agent", "settings", "set", "--item", item, "model=gpt-deep", "reasoning=minimal")
	send("model", v1.Delivery_DELIVERY_PROMPT)
	waitReply("Model: gpt-deep low")
	f.idle(item)

	// A question waits for the operator's answer.
	send("ask", v1.Delivery_DELIVERY_PROMPT)
	for deadline := time.Now().Add(10 * time.Second); !agentState().Asking; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no question")
		}
	}
	shown := string(f.run("agent", "answer", "--item", item))
	if !strings.Contains(shown, "Which color?") || !strings.Contains(shown, "2) Green") || !strings.Contains(shown, "What name?") {
		t.Fatalf("question: %s", shown)
	}
	f.run("agent", "answer", "--item", item, "Green", "Ada")
	waitReply("Chose: Green Ada")
	f.idle(item)

	// A message during a turn steers it, and history keeps the order.
	send("hold on", v1.Delivery_DELIVERY_PROMPT)
	time.Sleep(300 * time.Millisecond)
	send("steered", v1.Delivery_DELIVERY_STEER)
	waitReply("Echo: steered")
	f.idle(item)
	if messages := history(); len(messages) < 4 || messageText(messages[len(messages)-4]) != "hold on" || !strings.Contains(messageText(messages[len(messages)-3]), "Working on it.") || messageText(messages[len(messages)-2]) != "steered" || strings.Contains(messageText(messages[len(messages)-1]), "Working on it.") {
		var got []string
		for _, m := range messages {
			got = append(got, m.Role.String()+": "+messageText(m))
		}
		t.Fatalf("steered turn out of order:\n%s", strings.Join(got, "\n"))
	}

	// Stop interrupts the turn.
	send("hold again", v1.Delivery_DELIVERY_PROMPT)
	time.Sleep(300 * time.Millisecond)
	if _, err := f.clients.Agents.AbortTurn(ctx, connect.NewRequest(&v1.AbortTurnRequest{ItemId: item})); err != nil {
		t.Fatal(err)
	}
	waitReply("Working on it.")
	if messages := history(); !messages[len(messages)-1].Aborted {
		t.Fatalf("stopped turn: %v", messages[len(messages)-1])
	}
	f.idle(item)

	// A usage limit blocks the item on Codex.
	send("quota", v1.Delivery_DELIVERY_PROMPT)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		value, err := f.clients.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: item}))
		if err != nil {
			t.Fatal(err)
		}
		if blockers := value.Msg.Item.Blockers; len(blockers) == 1 && blockers[0].Kind == v1.BlockerKind_BLOCKER_KIND_USAGE {
			if blockers[0].Provider != "codex" {
				t.Fatalf("usage blocker: %v", blockers[0])
			}
			f.run("blocker", "clear", "--all", "--drop-follow-up", item)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no usage blocker: %v", value.Msg.Item.Blockers)
		}
	}

	// A new runtime resumes the thread from wi's copy of it; history stays.
	before := len(history())
	if _, err := f.clients.Agents.StopAgent(ctx, connect.NewRequest(&v1.StopAgentRequest{ItemId: item})); err != nil {
		t.Fatal(err)
	}
	send("after restart", v1.Delivery_DELIVERY_PROMPT)
	waitReply("Echo: after restart")
	if after := len(history()); after != before+2 {
		t.Fatalf("history across restart: %d then %d messages", before, after)
	}
	calls, _ := os.ReadFile(callLog)
	if !strings.Contains(string(calls), "thread/resume") || strings.Count(string(calls), "thread/start ") != 1 {
		t.Fatalf("calls: %s", calls)
	}
	// The account's own Codex home is never written: each runtime works in
	// its own overlay.
	if entries, _ := os.ReadDir(accountHome); len(entries) != 0 {
		t.Fatalf("account home written: %v", entries)
	}
}
