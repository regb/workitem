package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/creack/pty"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// wimux is a separate program that reaches the daemon through its API only.
// This drives the real binary against the fixture's daemon and a real tmux
// client on the fixture's own tmux server.
func (f *binaryFixture) wimux(repository string) {
	f.t.Run("wimux_enters_and_navigates_terminals", func(t *testing.T) {
		copy := *f
		copy.t = t
		f := &copy
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
		wimux := apitest.Command(t, "./cmd/wimux")
		socket := filepath.Join(f.root, "tmux", fmt.Sprintf("tmux-%d", os.Getuid()), "default")
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		tmux := func(args ...string) string {
			t.Helper()
			command := exec.Command("tmux", append([]string{"-S", socket}, args...)...)
			command.Env = f.env
			out, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("tmux %v: %v %s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		// The fixture filters lists by label; these items carry their own.
		run := func(current, client string, args ...string) (string, string, error) {
			command := exec.CommandContext(ctx, wimux, args...)
			command.Env = append(append([]string(nil), f.env...), "WI_LIST_LABELS=!", "WIMUX_WI="+f.wi, "WI_ID="+current, "WI_TMUX_CLIENT="+client)
			command.Dir = f.root
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			err := command.Run()
			return stdout.String(), stderr.String(), err
		}
		must := func(current, client string, args ...string) string {
			t.Helper()
			stdout, stderr, err := run(current, client, args...)
			if err != nil {
				t.Fatalf("wimux %v: %v\n%s%s", args, err, stdout, stderr)
			}
			return stdout
		}

		profiles, err := f.clients.Profiles.ListAgentProfiles(ctx, connect.NewRequest(&v1.ListAgentProfilesRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		driverConfig, _ := structpb.NewStruct(map[string]any{"emulated_tui": true})
		if _, err = f.clients.Profiles.PutAgentProfile(ctx, connect.NewRequest(&v1.PutAgentProfileRequest{Profile: &v1.AgentProfile{Name: "wimux-tui", Driver: "pi", Config: driverConfig}, ExpectedRevision: profiles.Msg.Revision})); err != nil {
			t.Fatal(err)
		}
		started, err := f.clients.Lifecycle.CreateAndStartItem(ctx, connect.NewRequest(&v1.CreateAndStartItemRequest{Item: &v1.CreateItemRequest{RepositoryId: repository, Title: "Wimux running", AgentProfile: "wimux-tui", Labels: []string{"wimux"}}, Start: &v1.StartOptions{Mode: v1.AgentMode_AGENT_MODE_TUI, SendNothing: true}}))
		if err != nil {
			t.Fatal(err)
		}
		apitest.Wait(t, f.clients, started.Msg.Job)
		running := started.Msg.Item.Id
		runningTerminal := f.idle(running).Terminal
		backlogItem, err := f.clients.Items.CreateItem(ctx, connect.NewRequest(&v1.CreateItemRequest{RepositoryId: repository, Title: "Wimux backlog", AgentProfile: "wimux-tui", Labels: []string{"wimux"}}))
		if err != nil {
			t.Fatal(err)
		}
		backlog := backlogItem.Msg.Item.Id
		t.Cleanup(func() {
			for _, item := range []string{running, backlog} {
				_, _ = f.command("close", item, "--force")
			}
		})

		// The core CLI no longer enters terminals, and says where that went.
		if out, err := f.command("switch", running); err == nil || !strings.Contains(string(out), "moved to wimux") {
			t.Fatalf("wi switch: %v %s", err, out)
		}

		// --json reports the terminal without needing a tmux client.
		var entered v1.GetAgentResponse
		if err := protojson.Unmarshal([]byte(must("", "", "--json", "switch", running)), &entered); err != nil {
			t.Fatal(err)
		}
		if entered.Agent.GetTerminal().GetSession() != runningTerminal.Session || entered.Agent.Terminal.TmuxSocket != socket {
			t.Fatalf("entered: %v", entered.Agent)
		}
		// Without a terminal to attach, it names the tmux target instead.
		if out := must("", "", "switch", running); !strings.Contains(out, "attach-session -t "+runningTerminal.Session+":agent") {
			t.Fatalf("non-interactive switch: %s", out)
		}

		// A real tmux client, on a pty, in a session of its own.
		operator := exec.Command("tmux", "-S", socket, "-f", "/dev/null", "new-session", "-s", "operator")
		operator.Env = append(append([]string(nil), f.env...), "TERM=xterm-256color")
		terminal, err := pty.Start(operator)
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = io.Copy(io.Discard, terminal) }()
		t.Cleanup(func() {
			kill := exec.Command("tmux", "-S", socket, "kill-session", "-t", "operator")
			kill.Env = f.env
			_ = kill.Run()
			_ = terminal.Close()
			_ = operator.Wait()
		})
		client := ""
		for deadline := time.Now().Add(10 * time.Second); client == "" && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			command := exec.Command("tmux", "-S", socket, "list-clients", "-F", "#{client_name}")
			command.Env = f.env
			out, _ := command.Output()
			client = strings.TrimSpace(string(out))
		}
		if client == "" {
			t.Fatal("no tmux client attached")
		}
		session := func() string { return tmux("display-message", "-p", "-c", client, "#{client_session}") }

		// Entering a backlog item starts it as a TUI and moves the client.
		must(running, client, "switch", backlog)
		backlogAgent := f.idle(backlog)
		if backlogAgent.Mode != v1.AgentMode_AGENT_MODE_TUI || backlogAgent.Terminal == nil || session() != backlogAgent.Terminal.Session {
			t.Fatalf("client is in %q, agent %v", session(), backlogAgent)
		}
		// wimux holds the control lease as a terminal client.
		control, err := f.clients.Control.GetControl(ctx, connect.NewRequest(&v1.GetControlRequest{ItemId: backlog, ClientId: "other"}))
		if err != nil || control.Msg.Control.GetLease().GetHolder() != "terminal" || !strings.HasSuffix(control.Msg.Control.Lease.ClientId, "/wimux") {
			t.Fatalf("the attached terminal does not control the agent: %v %v", control, err)
		}
		item, err := f.clients.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: backlog}))
		if err != nil || item.Msg.Item.State != v1.ItemState_ITEM_STATE_ACTIVE {
			t.Fatalf("backlog item was not started: %v %v", item, err)
		}

		// next walks the attention ring, here the two labelled items.
		if out := must(backlog, client, "next", "--label", "wimux"); session() != runningTerminal.Session {
			t.Fatalf("next left the client in %q: %s", session(), out)
		}
		left, err := f.clients.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: backlog}))
		if err != nil || left.Msg.Observation.GetActivity().GetLastReadAt() == nil {
			t.Fatalf("the item left was not marked read: %v %v", left, err)
		}

		// --close switches first, then closes the item left.
		must(running, client, "next", "--close", "--resolution", "abandoned", "--label", "wimux")
		if session() != backlogAgent.Terminal.Session {
			t.Fatalf("client is in %q after closing", session())
		}
		closed, err := f.clients.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: running}))
		if err != nil || closed.Msg.Item.State != v1.ItemState_ITEM_STATE_CLOSED || closed.Msg.Item.Resolution != v1.Resolution_RESOLUTION_ABANDONED {
			t.Fatalf("item left was not closed: %v %v", closed, err)
		}
		if out := must(backlog, client, "next", "--label", "wimux"); !strings.Contains(out, "no other item needs attention") {
			t.Fatalf("next with an empty ring: %s", out)
		}
	})
}
