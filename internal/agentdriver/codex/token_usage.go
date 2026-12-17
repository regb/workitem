package codex

import (
	"encoding/json"
	"fmt"

	protocol "github.com/regb/workitem/agentdriver/protocol"
)

// usageSupport declares what usage a rollout holds. Child threads (subagents
// and reviews) have rollouts of their own, whose usage the runtime copies
// beside the locator; see threads.go.
func usageSupport() *protocol.UsageSupport {
	return &protocol.UsageSupport{
		Coverage:      protocol.UsageCoveragePartial,
		Note:          "Codex child threads are counted only from runs of this wi version on",
		Files:         threadsDir + "/*.jsonl",
		Conversations: "sessions/codex/*/" + locatorName,
	}
}

// tokenUsage is a token count as Codex records it: cached input is part of
// the input, and reasoning part of the output.
type tokenUsage struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_output_tokens"`
	Total      int64 `json:"total_tokens"`
}

func (u tokenUsage) record(line uint64, l rolloutLine) protocol.UsageRecord {
	return protocol.UsageRecord{
		Line: line, Kind: protocol.UsageRequest, Timestamp: l.time(),
		Input: max(0, u.Input-u.Cached-u.CacheWrite), CacheRead: u.Cached, CacheWrite: u.CacheWrite,
		Output: u.Output, Reasoning: u.Reasoning,
	}
}

// usageRecord reads the token usage of a rollout line. Codex writes one
// token_usage_record per model request. Versions without them have only
// token_count events, which repeat the last request's usage whenever the
// rate limits change: the thread's running total tells requests apart.
func usageRecord(line uint64, l rolloutLine) (protocol.UsageRecord, bool) {
	switch l.Type {
	case "token_usage_record":
		var payload struct {
			ThreadID   string     `json:"thread_id"`
			RootTurnID string     `json:"root_turn_id"`
			TurnID     string     `json:"turn_id"`
			ResponseID string     `json:"response_id"`
			Model      string     `json:"model"`
			Usage      tokenUsage `json:"usage"`
		}
		if json.Unmarshal(l.Payload, &payload) != nil {
			return protocol.UsageRecord{}, false
		}
		record := payload.Usage.record(line, l)
		record.Model, record.Key = payload.Model, payload.ResponseID
		return record, true
	case "turn_context":
		var payload struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(l.Payload, &payload) != nil || payload.Model == "" {
			return protocol.UsageRecord{}, false
		}
		return protocol.UsageRecord{Line: line, Kind: protocol.UsageModel, Model: payload.Model, Timestamp: l.time()}, true
	case "event_msg":
		var payload struct {
			Type string `json:"type"`
			Info *struct {
				Total tokenUsage `json:"total_token_usage"`
				Last  tokenUsage `json:"last_token_usage"`
			} `json:"info"`
		}
		if json.Unmarshal(l.Payload, &payload) != nil || payload.Type != "token_count" || payload.Info == nil {
			return protocol.UsageRecord{}, false
		}
		record := payload.Info.Last.record(line, l)
		record.Key, record.Fallback = fmt.Sprintf("total:%d:%d", payload.Info.Total.Input, payload.Info.Total.Output), true
		return record, true
	}
	return protocol.UsageRecord{}, false
}
