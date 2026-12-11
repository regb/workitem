package main

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/types/known/structpb"
)

// TestCodexDriverTUIEndToEnd runs the Codex driver in a terminal: Codex's
// TUI (a fake `codex resume --remote`) in the agent's pane, wi's messages
// on the same app server, what is typed in the pane in the conversation,
// and the conversation going on headless after the TUI quits.
func TestCodexDriverTUIEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux unavailable")
	}
	f := newBinaryFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	codex := apitest.Command(t, "./internal/apitest/codexappserver")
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
	f.json(&started, "new", "--repo", repo.Repository.Id, "--title", "Codex TUI", "--agent", "codex", "--start", "--agent-mode", "tui", "--prompt", "hello there")
	item := started.Item.Id

	history := func() []string {
		t.Helper()
		value, err := f.clients.Agents.GetHistory(ctx, connect.NewRequest(&v1.GetHistoryRequest{ItemId: item}))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range value.Msg.Messages {
			out = append(out, m.Role.String()+": "+messageText(m))
		}
		return out
	}
	waitHistory := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			got := history()
			if len(got) > 0 && strings.Contains(got[len(got)-1], want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no %q in history:\n%s", want, strings.Join(got, "\n"))
			}
		}
	}
	agent, err := f.clients.Agents.GetAgent(ctx, connect.NewRequest(&v1.GetAgentRequest{ItemId: item}))
	if err != nil {
		t.Fatal(err)
	}
	target := agent.Msg.Agent.Terminal
	if agent.Msg.Agent.Mode != v1.AgentMode_AGENT_MODE_TUI || target == nil || agent.Msg.Agent.Capabilities.GetControl() != v1.ControlChannel_CONTROL_CHANNEL_STRUCTURED {
		t.Fatalf("agent: %v", agent.Msg.Agent)
	}
	tmux := func(args ...string) string {
		t.Helper()
		command := exec.CommandContext(ctx, "tmux", append([]string{"-S", target.TmuxSocket}, args...)...)
		command.Env = f.env
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux: %v %s", err, out)
		}
		return string(out)
	}
	pane := target.Session + ":" + target.Window
	waitScreen := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			screen := tmux("capture-pane", "-p", "-t", pane)
			if strings.Contains(screen, want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no %q on the screen:\n%s", want, screen)
			}
		}
	}

	// wi's first prompt is answered, and shows in the TUI.
	waitHistory("Echo: hello there")
	waitScreen("Codex: Echo: hello there")
	f.idle(item)

	// A message sent through wi reaches the same thread.
	f.run("send", item, "from wi")
	waitHistory("Echo: from wi")
	waitScreen("Codex: Echo: from wi")
	f.idle(item)

	// What is typed in the pane is the conversation's too.
	tmux("send-keys", "-t", pane, "-l", "typed here")
	tmux("send-keys", "-t", pane, "Enter")
	waitHistory("Echo: typed here")
	f.idle(item)

	// Quitting the TUI stops the agent.
	tmux("send-keys", "-t", pane, "-l", "/quit")
	tmux("send-keys", "-t", pane, "Enter")
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		agent, err := f.clients.Agents.GetAgent(ctx, connect.NewRequest(&v1.GetAgentRequest{ItemId: item}))
		if err != nil {
			t.Fatal(err)
		}
		if !agent.Msg.Agent.Online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent still online after its TUI quit: %v", agent.Msg.Agent)
		}
	}

	// The conversation goes on headless.
	before := len(history())
	f.run("agent", "runtime", "ensure", "--mode", "headless", item)
	f.run("send", item, "headless now")
	waitHistory("Echo: headless now")
	if got := history(); len(got) != before+2 {
		t.Fatalf("history across modes:\n%s", strings.Join(got, "\n"))
	}
}
