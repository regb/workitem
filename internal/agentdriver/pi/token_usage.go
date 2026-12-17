package pi

import (
	"encoding/json"
	"math"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
)

// UsageSupport declares what usage a session file holds: every request,
// compaction included, on every branch.
func UsageSupport() *driverprotocol.UsageSupport {
	return &driverprotocol.UsageSupport{Coverage: driverprotocol.UsageCoverageComplete, Conversations: "sessions/pi/*.jsonl"}
}

type piUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
	Reasoning  int64 `json:"reasoning"`
	Cost       struct {
		Total float64 `json:"total"`
	} `json:"cost"`
}

// UsageRecord reads the token usage of a session entry: an assistant
// message's, or a compaction's, which names no model and used the one before
// it. Entries on abandoned branches were paid for, so they count too.
func UsageRecord(line uint64, raw []byte) (driverprotocol.UsageRecord, bool) {
	var entry struct {
		Type      string   `json:"type"`
		ID        string   `json:"id"`
		Timestamp string   `json:"timestamp"`
		Usage     *piUsage `json:"usage"`
		Message   struct {
			Role     string   `json:"role"`
			Provider string   `json:"provider"`
			Model    string   `json:"model"`
			Usage    *piUsage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &entry) != nil {
		return driverprotocol.UsageRecord{}, false
	}
	record := driverprotocol.UsageRecord{Line: line, Key: entry.ID}
	usage := entry.Usage
	switch {
	case entry.Type == "message" && entry.Message.Role == "assistant":
		usage = entry.Message.Usage
		record.Kind, record.Provider, record.Model = driverprotocol.UsageRequest, entry.Message.Provider, entry.Message.Model
	case entry.Type == "compaction":
		record.Kind = driverprotocol.UsageCompaction
	default:
		return driverprotocol.UsageRecord{}, false
	}
	// A refused or aborted request reports zeros: nothing was used.
	if usage == nil || usage.Input+usage.Output+usage.CacheRead+usage.CacheWrite == 0 {
		return driverprotocol.UsageRecord{}, false
	}
	record.Timestamp, _ = time.Parse(time.RFC3339Nano, entry.Timestamp)
	record.Input, record.Output, record.CacheRead, record.CacheWrite, record.Reasoning = usage.Input, usage.Output, usage.CacheRead, usage.CacheWrite, usage.Reasoning
	if cost := usage.Cost.Total * 1e6; cost > 0 && cost < math.MaxInt64/4 {
		record.NativeCostMicroUSD = int64(math.Round(cost))
	}
	return record, true
}
