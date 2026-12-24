package main

import (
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
