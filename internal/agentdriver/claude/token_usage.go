package claude

import (
	"encoding/json"
	"time"

	protocol "github.com/regb/workitem/agentdriver/protocol"
)

// usageSupport declares what usage a transcript holds. Claude writes no
// usage for the request that summarizes a conversation, nor for helper
// requests of its own, such as naming the session, and keeps each subagent's
// requests in a file of its own.
func usageSupport() *protocol.UsageSupport {
	return &protocol.UsageSupport{
		Coverage:      protocol.UsageCoveragePartial,
		Note:          "Claude does not record the tokens of compaction requests, nor those of the small requests it makes in the background",
		Files:         "{name}/subagents/agent-*.jsonl",
		Conversations: "sessions/claude/*.jsonl",
	}
}

// syntheticModel marks a reply Claude Code wrote itself, without a request.
const syntheticModel = "<synthetic>"

// usageRecord reads the token usage of a transcript line. Claude writes one
// line per content block of a reply, each repeating the request's usage, and
// the early ones may hold a partial output count: the key names the request,
// for the reader to count it once.
func usageRecord(line uint64, data []byte) (protocol.UsageRecord, bool) {
	var entry struct {
		Type      string    `json:"type"`
		Subtype   string    `json:"subtype"`
		UUID      string    `json:"uuid"`
		Parent    *string   `json:"parentUuid"`
		Timestamp time.Time `json:"timestamp"`
		Sidechain bool      `json:"isSidechain"`
		RequestID string    `json:"requestId"`
		Message   struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage *struct {
				Input         int64 `json:"input_tokens"`
				Output        int64 `json:"output_tokens"`
				CacheRead     int64 `json:"cache_read_input_tokens"`
				CacheWrite    int64 `json:"cache_creation_input_tokens"`
				CacheCreation struct {
					Long int64 `json:"ephemeral_1h_input_tokens"`
				} `json:"cache_creation"`
				OutputDetails struct {
					Thinking int64 `json:"thinking_tokens"`
				} `json:"output_tokens_details"`
				ServerTools struct {
					WebSearches int64 `json:"web_search_requests"`
				} `json:"server_tool_use"`
				Speed string `json:"speed"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(data, &entry) != nil {
		return protocol.UsageRecord{}, false
	}
	if entry.Type == "system" && entry.Subtype == "compact_boundary" && !entry.Sidechain {
		return protocol.UsageRecord{Line: line, Key: "compact:" + entry.UUID, Kind: protocol.UsageCompaction, Timestamp: entry.Timestamp, Missing: true}, true
	}
	usage := entry.Message.Usage
	if entry.Type != "assistant" || usage == nil || entry.Message.Model == syntheticModel {
		return protocol.UsageRecord{}, false
	}
	// A subagent that continues its parent's context begins with a copy of
	// the message that launched it, which its parent's file holds too. Any
	// other reply follows something.
	if entry.Sidechain && entry.Parent == nil {
		return protocol.UsageRecord{}, false
	}
	record := protocol.UsageRecord{
		Line: line, Kind: protocol.UsageRequest, Model: entry.Message.Model, Timestamp: entry.Timestamp,
		Input: usage.Input, CacheRead: usage.CacheRead, CacheWrite: usage.CacheWrite, CacheWriteLong: usage.CacheCreation.Long,
		Output: usage.Output, Reasoning: usage.OutputDetails.Thinking, WebSearches: usage.ServerTools.WebSearches,
	}
	if entry.Message.ID != "" {
		record.Key = entry.Message.ID + ":" + entry.RequestID
	}
	if entry.Sidechain {
		record.Kind = protocol.UsageSubagent
	}
	// A fast request has prices of its own: it counts as a model of its own.
	if usage.Speed == "fast" {
		record.Model += "-fast"
	}
	return record, true
}
