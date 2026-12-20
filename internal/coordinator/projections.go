package coordinator

import (
	"strings"
	"time"
	"unicode"
)

const (
	AttentionActivityProjection = "attention_activity"
	RuntimeActivityProjection   = "runtime_activity"
)

type AttentionActivity struct {
	WorkItemID      string     `json:"work_item_id"`
	LastRequestedAt *time.Time `json:"last_requested_at,omitempty"`
	LastCompletedAt *time.Time `json:"last_completed_at,omitempty"`
	LastDeferredAt  *time.Time `json:"last_deferred_at,omitempty"`
	// In the durable projection, LastRequestedAt is the timestamp of the
	// native prompt identified by LastNativePromptID. API handoffs use the
	// receipt's creation time, independent of when the driver saves the prompt.
	LastNativePromptID string     `json:"last_native_prompt_id,omitempty"`
	LastAPIPromptAt    *time.Time `json:"last_api_prompt_at,omitempty"`
	// Read markers are operator intent recorded through attention events. An
	// unread mark keeps a response actionable even after it was opened.
	LastReadAt   *time.Time `json:"last_read_at,omitempty"`
	LastUnreadAt *time.Time `json:"last_unread_at,omitempty"`
	ObservedAt   time.Time  `json:"observed_at"`
	Source       string     `json:"source"`
}

type RuntimeActivity struct {
	WorkItemID   string `json:"work_item_id"`
	RuntimeID    string `json:"runtime_id,omitempty"`
	RuntimeState string `json:"runtime_state,omitempty"`
	// AgentState spans inner turns, retries, and compaction. Settlement records
	// completion; a native observation may reconcile the selected branch after
	// tree navigation or reload without fabricating another completion.
	AgentState string `json:"agent_state,omitempty"`
	// FailureReason is the reason code of the last failed settlement, such as
	// usage_limit, while the agent stays failed.
	FailureReason string `json:"failure_reason,omitempty"`
	// FailureProvider names whose quota ran out when FailureReason is
	// usage_limit.
	FailureProvider string     `json:"failure_provider,omitempty"`
	LeafID          string     `json:"leaf_id,omitempty"`
	TurnState       string     `json:"turn_state,omitempty"`
	LastEventAt     *time.Time `json:"last_event_at,omitempty"`
	LastRequestedAt *time.Time `json:"last_requested_at,omitempty"`
	LastCompletedAt *time.Time `json:"last_completed_at,omitempty"`
	ObservedAt      time.Time  `json:"observed_at"`
	Source          string     `json:"source"`
}

func compactIdentifier(value string, limit int) string {
	value = strings.ToValidUTF8(strings.TrimSpace(value), "")
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
	if len(value) > limit {
		value = value[:limit]
	}
	return value
}
