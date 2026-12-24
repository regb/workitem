package pi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/testutil"
)

// Whoever sends a message learns that Pi refused it, and why. The agent is
// never reported at work on it, and takes the message again under its ID.
func TestARefusedMessageReachesItsSender(t *testing.T) {
	dir := testutil.ShortTempDir(t)
	fakePi := filepath.Join(dir, "fake-pi")
	// The first message is refused, a later one with the same ID taken; one
	// named slow is not answered, and one named slash is Pi's own to handle.
	testutil.WriteScript(t, fakePi, `set -eu
refused=
while IFS= read -r line; do
  case "$line" in
    *wi-runtime-ready*)
      printf '%s\n' '{"id":"wi-runtime-ready","type":"response","command":"get_commands","success":true,"data":{"commands":[{"name":"wi-control-idle"}]}}' ;;
    *command-slow*) ;;
    *command-slash*)
      printf '%s\n' '{"id":"command-slash","type":"response","command":"prompt","success":true,"data":{"disposition":"handled"}}' ;;
    *command-prompt*)
      if [ -z "$refused" ]; then
        refused=1
        printf '%s\n' '{"id":"command-prompt","type":"response","command":"prompt","success":false,"error":"No API key found for amazon-bedrock.\n\nUse /login. See:\n  /private/providers.md"}'
      else
        printf '%s\n' '{"id":"command-prompt","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}'
        printf '%s\n' '{"type":"agent_start"}' '{"type":"agent_settled"}'
      fi ;;
  esac
done
`)
	itemID, runtimeID := "01K00000000000000000000000", "rpc-refusal"
	controlPath := filepath.Join(dir, "control.sock")
	events := recordEvents(t, filepath.Join(dir, "events.sock"))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- runNativeRPC(ctx, fakePi, nil, os.Environ(), ExecSpec{CWD: dir, WorkItemID: itemID, RuntimeID: runtimeID, ControlSocketPath: controlPath, EventSocketPath: events.path})
	}()
	events.waitFor(t, agent.EventRuntimeReady)
	send := func(id string) error {
		return agent.SubmitControlSocket(ctx, controlPath, agent.ControlCommand{ProtocolVersion: agent.RuntimeProtocolVersion, ID: id, RuntimeID: runtimeID, WorkItemID: itemID, RequestID: "request-" + id, Type: agent.CommandPrompt, RequireIdle: true, Message: "do it", CreatedAt: time.Now()})
	}

	err := send("command-prompt")
	if err == nil || err.Error() != "Pi refused the message: No API key found for amazon-bedrock." {
		t.Fatalf("the sender was told %v", err)
	}
	for _, event := range events.drain() {
		switch event.Type {
		case agent.EventCommandAccepted:
			t.Fatalf("a refused message was reported as work: %+v", event)
		case agent.EventCommandRejected:
			if event.DeliveryState != "not_sent" || event.ReasonCode != "native_auth_failed" || !event.Failed {
				t.Fatalf("refusal: %+v", event)
			}
		}
	}
	events.waitFor(t, agent.EventCommandRejected)

	if err := send("command-prompt"); err != nil {
		t.Fatalf("sent again: %v", err)
	}
	events.waitFor(t, agent.EventAgentSettled)

	// Handled by Pi itself, it ends without a turn.
	if err := send("command-slash"); err != nil {
		t.Fatal(err)
	}
	settled := false
	for _, event := range events.drain() {
		settled = settled || event.Type == agent.EventAgentSettled && event.RequestID == "request-command-slash"
	}
	if !settled {
		t.Fatal("a message Pi handled itself was not settled")
	}

	// Unanswered, it counts as handed over.
	began := time.Now()
	if err := send("command-slow"); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(began); waited < answerWait || waited > answerWait+3*time.Second {
		t.Fatalf("waited %s for Pi's answer", waited)
	}
	accepted := false
	for _, event := range events.drain() {
		accepted = accepted || event.Type == agent.EventCommandAccepted && event.RequestID == "request-command-slow"
	}
	if !accepted {
		t.Fatal("a message Pi has was not reported as work")
	}
	cancel()
	<-result
}

func TestRefusal(t *testing.T) {
	for message, code := range map[string]string{
		"No API key found for amazon-bedrock.\n\nUse /login": "native_auth_failed",
		"Authentication failed for \"x\".":                   "native_auth_failed",
		"No model selected.\n\nUse /login":                   "native_auth_failed",
		"Cannot submit a prompt while compaction is on.":     "native_command_rejected",
		"": "native_command_rejected",
	} {
		reason, got := refusal(message)
		if got != code || strings.Contains(reason.Error(), "/login") {
			t.Errorf("%q: %v, %s", message, reason, got)
		}
	}
}
