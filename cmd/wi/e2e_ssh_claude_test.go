package main

import (
	"os"
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
)

// TestCLISSHRealClaude runs a real Claude agent on the machine, cuts its
// connection during a turn, and takes its work back. It spends tokens, and
// runs only when given a login and an image with claude in it:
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
		"--prompt", "Run `sleep 15` with your Bash tool, in the foreground. Then write the output of `uname -s` to the file claude.txt in the current directory, and answer with the single word finished. Commit nothing.")
	item := started.Item
	busy := func() bool { return f.agent(item).Status == v1.AgentStatus_AGENT_STATUS_BUSY }
	f.until("the turn", busy)
	time.Sleep(5 * time.Second)
	f.machine.Kill()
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
