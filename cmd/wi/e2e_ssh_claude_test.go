package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
)

// Claude's own program takes its first prompt on a machine it never ran on,
// in either mode: no onboarding, trust or permission dialog waits for an
// answer. It has no login and reaches no API, so it spends nothing. It needs
// an image with claude in it:
//
//	SLOTDRIVER_LIVE=ssh SLOTDRIVER_LIVE_SSH_IMAGE=wi-sshtest-agents \
//	go test ./cmd/wi -run TestCLISSHClaudeStarts -v
//
// or, with SLOTDRIVER_LIVE=ssh-mac and any image, claude on this Mac.
func TestCLISSHClaudeStarts(t *testing.T) {
	if os.Getenv(sshtest.ImageVariable) == "" {
		t.Skipf("set %s to an image with claude in it", sshtest.ImageVariable)
	}
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			f := newRemoteFixture(t)
			f.run("env", "set", "--place", "remote", "ANTHROPIC_BASE_URL=http://127.0.0.1:9", "ANTHROPIC_AUTH_TOKEN=none", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
			if f.machine.OS == "darwin" {
				// A Mac's login shell sets its own PATH.
				f.run("env", "set", "--place", "remote", "PATH="+os.Getenv("PATH"))
			}
			var started v1.CreateAndStartItemResponse
			f.json(&started, "new", "--repo", f.repo, "--title", "Claude starts", "--agent", "claude", "--place", "remote", "--start", "--agent-mode", mode, "--prompt", "Say hello.")
			f.until("the prompt in Claude's conversation", func() bool {
				for _, message := range f.history(started.Item.Id) {
					if message.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.Contains(historyText(message), "Say hello.") {
						return true
					}
				}
				return false
			})
		})
	}
}

// TestCLISSHRealClaude runs a real Claude agent on the machine, resets its
// connection and then silences its network during a turn, and takes its work
// back. It spends tokens, and runs only when given a login and an image with
// claude in it:
//
//	SLOTDRIVER_LIVE=ssh SLOTDRIVER_LIVE_SSH_IMAGE=wi-sshtest-agents \
//	CLAUDE_CODE_OAUTH_TOKEN=... go test ./cmd/wi -run TestCLISSHRealClaude -v
func TestCLISSHRealClaude(t *testing.T) {
	const token = "CLAUDE_CODE_OAUTH_TOKEN"
	if os.Getenv(token) == "" || os.Getenv(sshtest.ImageVariable) == "" {
		t.Skipf("set %s and %s to run a real Claude agent over SSH", token, sshtest.ImageVariable)
	}
	f := newRemoteFixture(t, "--pass-environment", token)
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", f.repo, "--title", "Real Claude", "--agent", "claude", "--place", "remote", "--start", "--agent-mode", "headless",
		"--prompt", "Run `sleep 50` with your Bash tool, in the foreground. Then write the output of `uname -s` to the file claude.txt in the current directory, and answer with the single word finished. Commit nothing.")
	item := started.Item
	busy := func() bool { return f.agent(item).Status == v1.AgentStatus_AGENT_STATUS_BUSY }
	f.until("the turn", busy)
	time.Sleep(5 * time.Second)
	f.machine.Kill()
	time.Sleep(5 * time.Second)
	f.machine.Outage()
	time.Sleep(25 * time.Second)
	f.machine.Restore()
	f.until("the turn's end", func() bool {
		history := f.history(item.Id)
		return !busy() && len(history) > 1 && history[len(history)-1].Role == v1.MessageRole_MESSAGE_ROLE_ASSISTANT
	})
	history := f.history(item.Id)
	last := historyText(history[len(history)-1])
	t.Logf("Claude answered %q", last)
	if !strings.Contains(strings.ToLower(last), "finished") {
		t.Fatalf("the turn ended with %q (agent: %v)", last, f.agent(item))
	}
	if got := f.exported(item, "claude.txt"); strings.TrimSpace(got) != "Linux" {
		t.Fatalf("exported %q", got)
	}
}

// TestCLISSHClaudeMoves moves an item whose agent is Claude's own program
// between placements and back: headless from this machine, in a terminal
// between two slots elsewhere, since on this machine Claude first asks its
// user whether to trust the repository. As in TestCLISSHClaudeStarts it
// has no login and reaches no API: what is shown is that Claude resumes the
// same conversation in each checkout and takes a prompt there. It needs
// claude on this machine and in the image.
func TestCLISSHClaudeMoves(t *testing.T) {
	if os.Getenv(sshtest.ImageVariable) == "" {
		t.Skipf("set %s to an image with claude in it", sshtest.ImageVariable)
	}
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			f := newRemoteFixture(t)
			f.run("env", "set", "--repo", f.repo, "ANTHROPIC_BASE_URL=http://127.0.0.1:9", "ANTHROPIC_AUTH_TOKEN=none", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
			home := "local"
			if mode == "tui" {
				home = "elsewhere"
				args := []string{"placement", "profile", "add", home, "--driver", "ssh", "--checkout-mode", "clone", "--set"}
				for key, value := range f.machine.Config() {
					args = append(args, fmt.Sprintf("%s=%v", key, value))
				}
				f.run(args...)
			}
			var started v1.CreateAndStartItemResponse
			f.json(&started, "new", "--repo", f.repo, "--title", "Claude moves", "--agent", "claude", "--place", home, "--start", "--agent-mode", mode, "--prompt", "First at home.")
			item := started.Item.Id
			said := []string{"First at home."}
			check := func(where string) {
				t.Helper()
				f.until("the conversation "+where, func() bool {
					var all strings.Builder
					for _, message := range f.history(item) {
						if message.Role == v1.MessageRole_MESSAGE_ROLE_USER {
							all.WriteString(historyText(message) + "\n")
						}
					}
					for _, text := range said {
						if !strings.Contains(all.String(), text) {
							return false
						}
					}
					return true
				})
			}
			check("at home")
			for _, place := range []string{"remote", home} {
				// Claude still tries to reach its API.
				f.run("move", item, "--place", place, "--force")
				if agent := f.agent(started.Item); !agent.Online || agent.Mode != v1.AgentMode(v1.AgentMode_value["AGENT_MODE_"+strings.ToUpper(mode)]) {
					t.Fatalf("on %s, the agent: %v", place, agent)
				}
				f.run("send", item, "Then on "+place+".")
				said = append(said, "Then on "+place+".")
				check("on " + place)
			}
		})
	}
}
