package antigravity

import protocol "github.com/regb/workitem/agentdriver/protocol"

// usageSupport declares what usage a journal holds: what agy reports when a
// prompt returns.
func usageSupport() *protocol.UsageSupport {
	return &protocol.UsageSupport{
		Coverage:      protocol.UsageCoveragePartial,
		Note:          "Antigravity reports tokens only for prompts, not for work it resumes by itself, and wi kept none before it recorded usage",
		Conversations: "sessions/antigravity/*.jsonl",
	}
}

// usageRecord reads the token usage of a journal record.
func usageRecord(line uint64, r Record) (protocol.UsageRecord, bool) {
	if r.Type != recordUsage || r.Usage == nil {
		return protocol.UsageRecord{}, false
	}
	return protocol.UsageRecord{
		Line: line, Key: r.ID, Kind: protocol.UsageRequest, Model: r.Model, Timestamp: r.Timestamp, Requests: r.Requests,
		Input: r.Usage.InputTokens, CacheRead: r.Usage.CachedReadTokens, CacheWrite: r.Usage.CachedWriteTokens,
		Output: r.Usage.OutputTokens, Reasoning: r.Usage.ThoughtTokens,
	}, true
}
