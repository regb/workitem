package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agentdriver/oneshot"
)

// neutralInstructions replace Claude Code's system prompt when a request
// brings none: its own would describe a coding agent.
const neutralInstructions = "Answer the user's message directly."

// Invoke sends one prompt to the configured model through `claude --print`:
// no tools, MCP servers, hooks, slash commands or saved session, and the
// request's instructions in place of Claude Code's system prompt.
func Invoke(ctx context.Context, c Config, request protocol.ModelInvokeRequest) (protocol.ModelInvokeResult, error) {
	if err := request.Validate(); err != nil {
		return protocol.ModelInvokeResult{}, err
	}
	path := c.Executable
	if path == "" {
		path = "claude"
	}
	instructions := request.Instructions
	if instructions == "" {
		instructions = neutralInstructions
	}
	output, err := oneshot.Run(ctx, oneshot.Command{
		Name:        "Claude",
		OutputLimit: oneshot.EventsLimit,
		Path:        path,
		Args: func(dir string) ([]string, error) {
			settings := filepath.Join(dir, "settings.json")
			if err := os.WriteFile(settings, []byte(`{"disableAllHooks":true,"autoMemoryEnabled":false}`), 0600); err != nil {
				return nil, err
			}
			args := []string{"--print", "--output-format", "json", "--dangerously-skip-permissions", "--no-session-persistence", "--tools", "", "--disable-slash-commands", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--setting-sources", "user", "--settings", settings, "--system-prompt", instructions}
			if c.Model != "" {
				args = append(args, "--model", c.Model)
			}
			if c.Reasoning != "" {
				args = append(args, "--effort", c.Reasoning)
			}
			return args, nil
		},
		Stdin: request.Prompt,
		Drop:  []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_PROJECT_DIR_NAME", "CLAUDE_CODE_ENTRYPOINT"},
	})
	if err != nil {
		return protocol.ModelInvokeResult{}, err
	}
	return invokeAnswer(output)
}

// invokeAnswer reads the result Claude prints: the answer, and its usage by
// model. Output that is no result is the answer itself.
func invokeAnswer(output string) (protocol.ModelInvokeResult, error) {
	var result struct {
		Type    string `json:"type"`
		Result  string `json:"result"`
		IsError bool   `json:"is_error"`
		Models  map[string]struct {
			Input      int64   `json:"inputTokens"`
			Output     int64   `json:"outputTokens"`
			CacheRead  int64   `json:"cacheReadInputTokens"`
			CacheWrite int64   `json:"cacheCreationInputTokens"`
			Long       int64   `json:"cacheCreationEphemeral1hInputTokens"`
			Thinking   int64   `json:"thinkingTokens"`
			Searches   int64   `json:"webSearchRequests"`
			CostUSD    float64 `json:"costUSD"`
		} `json:"modelUsage"`
	}
	if json.Unmarshal([]byte(output), &result) != nil || result.Type != "result" {
		return oneshot.Answer("Claude", output, nil)
	}
	if result.IsError {
		line, _, _ := strings.Cut(result.Result, "\n")
		return protocol.ModelInvokeResult{}, fmt.Errorf("Claude: %.200s", line)
	}
	var usage []protocol.UsageRecord
	for model, u := range result.Models {
		usage = append(usage, protocol.UsageRecord{
			Kind: protocol.UsageInvocation, Model: model, Timestamp: time.Now().UTC(),
			Input: u.Input, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, CacheWriteLong: u.Long,
			Output: u.Output, Reasoning: u.Thinking, WebSearches: u.Searches,
			NativeCostMicroUSD: int64(math.Round(u.CostUSD * 1e6)),
		})
	}
	return oneshot.Answer("Claude", result.Result, usage)
}
