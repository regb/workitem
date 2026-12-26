package main

import (
	"os/exec"
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
)

// TestCLIMoveEndToEnd starts an item on the host, moves it to a slot that
// shares nothing with it and back, headless and in a terminal: the agent
// runs in the same mode at each stop, with its files and conversation.
func TestCLIMoveEndToEnd(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) { testCLIMove(t, mode) })
	}
}

// TestCLISSHMove does the same between this machine and a Linux one.
func TestCLISSHMove(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRemoteFixture(t)
			f.moveThereAndBack(t, f.repo, "remote", mode)
		})
	}
}

// TestCLIDockerMove does the same with a container.
func TestCLIDockerMove(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			image := sshtest.Image(t, "docker")
			f := newPlacedFixture(t, "docker", map[string]any{"image": image, "user": "box", "cli": sshtest.DockerCLI(t, "wi-dockertest-")})
			f.moveThereAndBack(t, f.repo, "remote", mode)
		})
	}
}

func testCLIMove(t *testing.T, mode string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixture(t)
	repo, _ := f.relayedPlacement()
	f.moveThereAndBack(t, repo, "test-relayed", mode)
}

func (f *binaryFixture) moveThereAndBack(t *testing.T, repo, away, mode string) {
	t.Helper()
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", repo, "--title", "Moving work", "--place", "local", "--start", "--agent-mode", mode, "--prompt", "write file from-agent.txt")
	item := started.Item.Id
	f.historyReady(item, 2)
	f.idle(item)
	for _, place := range []string{away, "local"} {
		var moved v1.MoveItemResponse
		f.json(&moved, "move", item, "--place", place)
		checkout := moved.Item.Checkout
		if checkout.Executor != place || (checkout.Claim.GetPlacement().GetTransport() == "relayed") != (place == away) {
			t.Fatalf("on %s: %v", place, checkout)
		}
		f.idle(item)
		var agent v1.GetAgentResponse
		f.json(&agent, "agent", "runtime", "status", "--item", item)
		if want := v1.AgentMode(v1.AgentMode_value["AGENT_MODE_"+strings.ToUpper(mode)]); !agent.Agent.GetOnline() || agent.Agent.GetMode() != want {
			t.Fatalf("on %s, the agent: %v", place, agent.Agent)
		}
		for command, want := range map[string]string{"cat from-agent.txt": "written by the agent", "git status --porcelain": "?? from-agent.txt"} {
			if out := string(f.run("send", item, "--wait", "run command "+command)); !strings.Contains(out, want) {
				t.Fatalf("on %s: %q", place, out)
			}
		}
	}
	f.historyReady(item, 10)
}
