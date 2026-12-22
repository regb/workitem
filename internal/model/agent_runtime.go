package model

import (
	"strings"
	"time"
	"unicode/utf8"
)

const (
	AgentRuntimeStarting = "starting"
	AgentRuntimeRunning  = "running"
	AgentRuntimeStopping = "stopping"
	AgentRuntimeStopped  = "stopped"
	AgentRuntimeProblem  = "problem"
)

// AgentRuntime records the rebuildable local process/control-plane handles for
// the primary agent. The durable conversation identity remains in the manifest.
type RuntimeCapabilities struct {
	LiveContent bool `json:"live_content,omitempty"`
	IdleGuard   bool `json:"idle_guard,omitempty"`
	ImageInput  bool `json:"image_input,omitempty"`
	NativeTUI   bool `json:"native_tui"`
	Headless    bool `json:"headless"`
	Streaming   bool `json:"streaming"`
	Prompt      bool `json:"prompt"`
	Steering    bool `json:"steering"`
	FollowUp    bool `json:"follow_up"`
	Cancel      bool `json:"cancel"`
	Monitor     bool `json:"monitor"`
	// Control is the driver-reported control channel kind; see ControlChannel.
	Control string `json:"control,omitempty"`
	// Settings are the profile settings this runtime can change live.
	Settings []string `json:"settings,omitempty"`
	// Answer means the runtime answers the agent's questions.
	Answer bool `json:"answer,omitempty"`
}

// LiveSetting reports whether the runtime can change a setting while running.
func (c RuntimeCapabilities) LiveSetting(name string) bool {
	for _, setting := range c.Settings {
		if setting == name {
			return true
		}
	}
	return false
}

type AgentRuntime struct {
	ID             string `json:"id"`
	Generation     uint32 `json:"generation,omitempty"`
	WorkItemID     string `json:"work_item_id"`
	Mode           string `json:"mode"`
	State          string `json:"state"`
	ConversationID string `json:"conversation_id"`
	Executor       string `json:"executor,omitempty"`
	// Profile, Account and Placement are the agent profile, its account and
	// the placement profile the runtime started with: the item's may change
	// while it runs. Account is empty for the harness's own login.
	Profile                  string              `json:"profile,omitempty"`
	Account                  string              `json:"account,omitempty"`
	Placement                string              `json:"placement,omitempty"`
	WorkspaceClaimID         string              `json:"workspace_claim_id,omitempty"`
	WorkspaceClaimGeneration uint64              `json:"workspace_claim_generation,omitempty"`
	Capabilities             RuntimeCapabilities `json:"capabilities"`
	HostPID                  int                 `json:"host_pid,omitempty"`
	HostProcessGroup         int                 `json:"host_process_group,omitempty"`
	HostStartTime            uint64              `json:"host_start_time,omitempty"`
	StartedAt                time.Time           `json:"started_at"`
	UpdatedAt                time.Time           `json:"updated_at"`
	StoppedAt                *time.Time          `json:"stopped_at,omitempty"`
	Readiness                string              `json:"readiness,omitempty"`
	ReadinessReasonCode      string              `json:"readiness_reason_code,omitempty"`
	ReadinessObservedAt      *time.Time          `json:"readiness_observed_at,omitempty"`
	// Settings are the model and reasoning level the agent reports running
	// with. They are an observation; the item's settings remain the intent.
	Settings map[string]string `json:"settings,omitempty"`
	// Problem is why a runtime in the problem state ended, or why its slot
	// stopped it: the runtime host's error, one line and bounded. Its terminal, where the host
	// printed it, may be gone.
	Problem string `json:"problem,omitempty"`
	// Connection is ConnectionReconnecting or ConnectionUnreachable while
	// the runtime host cannot reach the agent in its slot, since
	// ConnectionLostAt; empty while it does. The agent works on meanwhile.
	Connection       string     `json:"connection,omitempty"`
	ConnectionLostAt *time.Time `json:"connection_lost_at,omitempty"`
}

// States of a runtime's lost connection to its slot.
const (
	ConnectionReconnecting = "reconnecting"
	ConnectionUnreachable  = "unreachable"
)

// Disconnected explains that the agent cannot be reached, or is empty.
func (r *AgentRuntime) Disconnected() string {
	if r == nil || r.Connection == "" {
		return ""
	}
	since := ""
	if r.ConnectionLostAt != nil {
		since = " since " + r.ConnectionLostAt.UTC().Format("2006-01-02 15:04:05 MST")
	}
	if r.Connection == ConnectionUnreachable {
		return "its slot is unreachable" + since + "; still trying to reconnect"
	}
	return "reconnecting to its slot" + since
}

// MaxRuntimeProblem bounds AgentRuntime.Problem in bytes.
const MaxRuntimeProblem = 1000

// RuntimeProblem makes an error a runtime's Problem: one line, bounded.
func RuntimeProblem(err error) string {
	if err == nil {
		return ""
	}
	text := strings.Join(strings.Fields(err.Error()), " ")
	if len(text) > MaxRuntimeProblem {
		cut := MaxRuntimeProblem
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "…"
	}
	return text
}
