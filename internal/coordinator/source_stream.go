package coordinator

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"time"

	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/model"
)

const (
	runtimeBatchRecords = 1000
	runtimeBatchBytes   = 4 << 20
)

type runtimeEventHeader struct {
	ProtocolVersion  int       `json:"protocol_version"`
	EventID          string    `json:"event_id,omitempty"`
	RuntimeID        string    `json:"runtime_id"`
	WorkItemID       string    `json:"work_item_id"`
	Type             string    `json:"type"`
	Timestamp        time.Time `json:"timestamp"`
	CommandID        string    `json:"command_id,omitempty"`
	RequestID        string    `json:"request_id,omitempty"`
	Role             string    `json:"role,omitempty"`
	ToolCallID       string    `json:"tool_call_id,omitempty"`
	ToolName         string    `json:"tool_name,omitempty"`
	Backend          string    `json:"backend,omitempty"`
	BackendEventType string    `json:"backend_event_type,omitempty"`
	Failed           bool      `json:"failed,omitempty"`
	Outcome          string    `json:"outcome,omitempty"`
	Readiness        string    `json:"readiness,omitempty"`
	// AgentState is a native current-state observation, not inferred settlement.
	AgentState string `json:"agent_state,omitempty"`
	LeafID     string `json:"leaf_id,omitempty"`
	// ReasonCode says why a settlement failed, such as usage_limit.
	ReasonCode string `json:"reason_code,omitempty"`
	// UsageProvider names whose quota ran out on a usage_limit failure.
	UsageProvider string `json:"usage_provider,omitempty"`
	// DeliveryState is what became of a command, such as not_sent.
	DeliveryState string `json:"delivery_state,omitempty"`
}

func fileFingerprint(file *os.File, size int64) (string, error) {
	if size < 0 {
		return "", errors.New("invalid fingerprint size")
	}
	data := make([]byte, size)
	if size > 0 {
		if _, err := file.ReadAt(data, 0); err != nil && err != io.EOF {
			return "", err
		}
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func readBoundedJSONLine(reader *bufio.Reader, limit int) (line []byte, consumed int64, complete, oversized bool, resultErr error) {
	for {
		fragment, err := reader.ReadSlice('\n')
		consumed += int64(len(fragment))
		if !oversized {
			if len(line)+len(fragment) > limit {
				line = nil
				oversized = true
			} else {
				line = append(line, fragment...)
			}
		}
		switch {
		case err == nil:
			return bytes.TrimSpace(line), consumed, true, oversized, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return nil, 0, false, oversized, nil
		default:
			return nil, consumed, false, oversized, err
		}
	}
}

func loadRuntimeActivity(database *Database, itemID string) (RuntimeActivity, bool, error) {
	activity := RuntimeActivity{WorkItemID: itemID}
	found, err := database.ReadProjection(RuntimeActivityProjection, itemID, &activity)
	return activity, found, err
}

func applyRuntimeActivity(activity *RuntimeActivity, event runtimeEventHeader, itemID, runtimeID string) bool {
	if activity.LastEventAt != nil && event.Timestamp.Before(*activity.LastEventAt) {
		return false
	}
	if activity.RuntimeID != "" && activity.RuntimeID != runtimeID {
		*activity = RuntimeActivity{WorkItemID: itemID}
	}
	at := event.Timestamp.UTC()
	activity.WorkItemID = itemID
	activity.RuntimeID = runtimeID
	activity.LastEventAt = &at
	switch event.Type {
	case agent.EventRuntimeReady:
		activity.RuntimeState = model.AgentRuntimeRunning
		if activity.AgentState != "active" && activity.AgentState != "failed" && activity.AgentState != "idle" {
			activity.AgentState = ""
		}
		if activity.AgentState == "active" {
			activity.TurnState = "busy"
		} else if activity.AgentState == "failed" {
			activity.TurnState = "failed"
		} else {
			activity.TurnState = "idle"
		}
		if event.Readiness == "busy" && activity.AgentState != "active" {
			activity.AgentState = ""
			activity.TurnState = "busy"
		}
	case agent.EventRuntimeStatus:
		if event.AgentState != "" {
			activity.AgentState = event.AgentState
			activity.LeafID = event.LeafID
			switch event.AgentState {
			case "active":
				activity.TurnState = "busy"
			case "idle":
				activity.TurnState = "idle"
			case "failed":
				activity.TurnState = "failed"
			}
			break
		}
		if (event.Readiness == "busy" || promptReceived(event.Readiness, event.ReasonCode)) && activity.AgentState != "active" {
			activity.AgentState = ""
			activity.TurnState = "busy"
			if promptReceived(event.Readiness, event.ReasonCode) {
				activity.LastRequestedAt = &at
			}
		}
	case agent.EventAgentStarted:
		activity.FailureReason, activity.FailureProvider = "", ""
		activity.AgentState = "active"
		activity.RuntimeState = model.AgentRuntimeRunning
		activity.TurnState = "busy"
		activity.LastRequestedAt = &at
	case agent.EventRuntimeStopping:
		activity.RuntimeState = model.AgentRuntimeStopping
	case agent.EventRuntimeFailed:
		activity.RuntimeState = model.AgentRuntimeProblem
	case agent.EventCommandAccepted:
		activity.RuntimeState = recovered(activity.RuntimeState)
		if activity.AgentState != "active" {
			activity.AgentState = ""
		}
		activity.TurnState = "busy"
		activity.LastRequestedAt = &at
	case agent.EventCommandRejected:
		// The agent does not have the message, so an acceptance reported
		// before is void: without a turn of its own, the agent is not at work.
		if activity.AgentState == "active" || event.DeliveryState != "not_sent" {
			break
		}
		if activity.TurnState == "busy" {
			activity.TurnState = "idle"
		}
		if event.ReasonCode == "native_auth_failed" {
			// It refuses the next one too, until someone logs it in.
			activity.AgentState = "failed"
			activity.TurnState = "failed"
			activity.FailureReason, activity.FailureProvider = event.ReasonCode, ""
		}
	case agent.EventTurnStarted, agent.EventToolStarted:
		activity.RuntimeState = recovered(activity.RuntimeState)
		activity.TurnState = "busy"
		activity.LastRequestedAt = &at
	case agent.EventTurnEnded:
		// One model response ending is not session settlement. Pi can recover,
		// retry, compact, or continue through queued work after this boundary.
		if activity.AgentState != "active" {
			activity.TurnState = ""
			if event.Failed {
				activity.AgentState = "failed"
				activity.TurnState = "failed"
			}
		}
	case agent.EventAgentSettled:
		activity.AgentState = ""
		activity.TurnState = "idle"
		if event.Outcome == "completed" {
			activity.AgentState = "settled"
		}
		activity.FailureReason, activity.FailureProvider = "", ""
		if event.Failed || event.Outcome == "failed" {
			activity.AgentState = "failed"
			activity.TurnState = "failed"
			activity.FailureReason, activity.FailureProvider = event.ReasonCode, event.UsageProvider
		}
		activity.LastCompletedAt = &at
	case agent.EventMessageCompleted:
		activity.RuntimeState = recovered(activity.RuntimeState)
		if activity.AgentState != "active" && (event.Role == "assistant" || event.Role == "") {
			activity.LastCompletedAt = &at
		}
	case agent.EventToolCompleted:
		activity.RuntimeState = recovered(activity.RuntimeState)
	}
	return true
}

// recovered is a runtime's state once it reports new work after a failure:
// a runtime that goes on working is running, not failed. A report of its
// state alone does not prove it works, and a failed turn is the agent
// state's to say; other states are kept.
func recovered(state string) string {
	if state == model.AgentRuntimeProblem {
		return model.AgentRuntimeRunning
	}
	return state
}
