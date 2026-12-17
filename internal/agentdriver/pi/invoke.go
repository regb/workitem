package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agentdriver/oneshot"
)

// neutralInstructions replace Pi's system prompt when a request brings none.
const neutralInstructions = "Answer the user's message directly."

// Invoke sends one prompt to the configured model through `pi --print`: no
// session, tools, extensions, skills, prompt templates or context files, and
// the request's instructions as the system prompt. Reasoning is off unless
// the config sets it.
func Invoke(ctx context.Context, c Config, request driverprotocol.ModelInvokeRequest) (driverprotocol.ModelInvokeResult, error) {
	if err := request.Validate(); err != nil {
		return driverprotocol.ModelInvokeResult{}, err
	}
	path := c.Executable
	if path == "" {
		path = "pi"
	}
	instructions := request.Instructions
	if instructions == "" {
		instructions = neutralInstructions
	}
	thinking := c.Reasoning
	if thinking == "" {
		thinking = "off"
	}
	output, err := oneshot.Run(ctx, oneshot.Command{
		Name:        "Pi",
		OutputLimit: oneshot.EventsLimit,
		Path:        path,
		Args: func(string) ([]string, error) {
			args := []string{"--print", "--mode", "json", "--no-session", "--no-tools", "--no-extensions", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files", "--no-approve", "--thinking", thinking, "--system-prompt", instructions}
			if c.Model != "" {
				args = append(args, "--model", c.Model)
			}
			return args, nil
		},
		Stdin: request.Prompt,
		Drop:  []string{"PI_SESSION_ID", "PI_CODING_AGENT_SESSION_DIR"},
	})
	if err != nil {
		return driverprotocol.ModelInvokeResult{}, err
	}
	return invokeAnswer(output)
}

// invokeAnswer reads the events Pi prints in its JSON mode: the last reply is
// the answer, and each reply carries its usage. Output that holds no events
// is the answer itself.
func invokeAnswer(output string) (driverprotocol.ModelInvokeResult, error) {
	text, events := "", false
	var usage []driverprotocol.UsageRecord
	for line := range strings.Lines(output) {
		var event struct {
			Type    string `json:"type"`
			Message struct {
				Role         string `json:"role"`
				StopReason   string `json:"stopReason"`
				ErrorMessage string `json:"errorMessage"`
				Content      []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Type == "" {
			continue
		}
		events = true
		if event.Type != "message_end" || event.Message.Role != "assistant" {
			continue
		}
		if event.Message.StopReason == "error" {
			return driverprotocol.ModelInvokeResult{}, fmt.Errorf("Pi: %.200s", event.Message.ErrorMessage)
		}
		text = ""
		for _, block := range event.Message.Content {
			if block.Type == "text" {
				text += block.Text
			}
		}
		// The event holds the message a session entry would.
		if record, ok := UsageRecord(0, []byte(strings.Replace(line, `"message_end"`, `"message"`, 1))); ok {
			record.Kind, record.Timestamp = driverprotocol.UsageInvocation, time.Now().UTC()
			usage = append(usage, record)
		}
	}
	if !events {
		text = output
	}
	return oneshot.Answer("Pi", text, usage)
}
