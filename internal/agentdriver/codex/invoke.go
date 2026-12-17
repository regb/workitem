package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agentdriver/oneshot"
)

// Invoke sends one prompt to the configured model through `codex exec`:
// ephemeral, so no conversation is recorded, read-only, in an empty
// directory, with the prompt on standard input. Codex prints the final
// events on standard output, the final message among them. exec has
// no system prompt of its own to replace, so the instructions lead the
// prompt.
func Invoke(ctx context.Context, c Config, request protocol.ModelInvokeRequest) (protocol.ModelInvokeResult, error) {
	if err := request.Validate(); err != nil {
		return protocol.ModelInvokeResult{}, err
	}
	prompt := request.Prompt
	if request.Instructions != "" {
		prompt = request.Instructions + "\n\n" + prompt
	}
	env := map[string]string{}
	// An account's home: the daemon gives the driver CODEX_HOME for it.
	if home := os.Getenv(homeVariable); home != "" {
		env[homeVariable] = home
	}
	output, err := oneshot.Run(ctx, oneshot.Command{
		Name:        "Codex",
		OutputLimit: oneshot.EventsLimit,
		Path:        c.Executable,
		Stdin:       prompt,
		Args: func(string) ([]string, error) {
			args := []string{"exec", "--json", "--ephemeral", "--sandbox", "read-only", "--skip-git-repo-check", "--color", "never", "-c", "check_for_update_on_startup=false"}
			if c.Model != "" {
				args = append(args, "--model", c.Model)
			}
			if c.Reasoning != "" {
				args = append(args, "-c", "model_reasoning_effort="+codexReasoning(c.Reasoning))
			}
			for _, override := range c.Overrides {
				args = append(args, "-c", override)
			}
			return append(args, "-"), nil
		},
		Env: env,
	})
	if err != nil {
		return protocol.ModelInvokeResult{}, err
	}
	return invokeAnswer(output, c.Model)
}

// invokeAnswer reads the events `codex exec --json` prints: the last message
// is the answer, and each turn reports its usage, without naming the model.
// Output that holds no events is the answer itself.
func invokeAnswer(output, model string) (protocol.ModelInvokeResult, error) {
	text, events := "", false
	var usage []protocol.UsageRecord
	for line := range strings.Lines(output) {
		var event struct {
			Type string `json:"type"`
			Item struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
			Usage *tokenUsage `json:"usage"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Type == "" {
			continue
		}
		events = true
		switch {
		case event.Type == "item.completed" && event.Item.Type == "agent_message":
			text = event.Item.Text
		case event.Type == "turn.completed" && event.Usage != nil:
			record := event.Usage.record(0, rolloutLine{})
			record.Kind, record.Model, record.Timestamp = protocol.UsageInvocation, model, time.Now().UTC()
			usage = append(usage, record)
		case event.Type == "turn.failed":
			return protocol.ModelInvokeResult{}, fmt.Errorf("Codex: %.200s", event.Error.Message)
		}
	}
	if !events {
		text = output
	}
	return oneshot.Answer("Codex", text, usage)
}
