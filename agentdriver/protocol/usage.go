package driverprotocol

import "time"

// Kinds of usage records.
const (
	// UsageRequest is one model request of the conversation's agent.
	UsageRequest = "request"
	// UsageCompaction is the request that summarized the conversation.
	UsageCompaction = "compaction"
	// UsageSubagent is one model request of a subagent or child thread.
	UsageSubagent = "subagent"
	// UsageInvocation is a model call outside any conversation.
	UsageInvocation = "invocation"
	// UsageModel carries no tokens: it names the provider and model of the
	// later records of the same file that name none.
	UsageModel = "model"
)

// UsageRecord is the token usage one native line reports, for one model
// request unless Requests says otherwise. Its token classes are disjoint, but for the two subsets named
// below, so their sum is what the request processed.
type UsageRecord struct {
	Line uint64 `json:"line,omitempty"`
	// Key identifies the request within its file. Lines that repeat a key
	// report the same request, possibly before it was complete: the largest
	// value of each class counts, once.
	Key       string    `json:"key,omitempty"`
	Kind      string    `json:"kind"`
	Provider  string    `json:"provider,omitempty"`
	Model     string    `json:"model,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
	// Requests is how many model requests the record sums; 0 means one.
	Requests int64 `json:"requests,omitempty"`
	// Input is the input neither read from nor written to a cache.
	Input      int64 `json:"input,omitempty"`
	CacheRead  int64 `json:"cache_read,omitempty"`
	CacheWrite int64 `json:"cache_write,omitempty"`
	// CacheWriteLong is the part of CacheWrite with the long lifetime.
	CacheWriteLong int64 `json:"cache_write_long,omitempty"`
	// Output includes Reasoning.
	Output      int64 `json:"output,omitempty"`
	Reasoning   int64 `json:"reasoning,omitempty"`
	WebSearches int64 `json:"web_searches,omitempty"`
	// NativeCostMicroUSD is the harness's own price for the request.
	NativeCostMicroUSD int64 `json:"native_cost_micro_usd,omitempty"`
	// Missing marks a request the file shows without its tokens.
	Missing bool `json:"missing,omitempty"`
	// Fallback marks a record derived from a less precise source. It counts
	// only while the file has shown no record without this mark.
	Fallback bool `json:"fallback,omitempty"`
}

// Coverage of a driver's usage records.
const (
	UsageCoverageComplete = "complete"
	UsageCoveragePartial  = "partial"
	UsageCoverageNone     = "none"
)

// UsageSupport says what usage a driver's decode reports, and where.
type UsageSupport struct {
	Coverage string `json:"coverage"`
	// Note says what is not covered, in one sentence.
	Note string `json:"note,omitempty"`
	// Files is a glob of further files holding usage of a conversation,
	// relative to the directory of its locator. "{name}" stands for the
	// locator's base name without its extension. The same decode reads them,
	// for usage only.
	Files string `json:"files,omitempty"`
	// Conversations is a glob of an item's conversation locators, relative to
	// the item's directory: it finds the conversations an item had before its
	// current one.
	Conversations string `json:"conversations,omitempty"`
}
