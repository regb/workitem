// Package driverprotocol defines the versioned wire contract between wi and
// external coding-agent drivers. It intentionally has no dependencies on wi's
// internal packages so driver implementations may import it directly.
package driverprotocol

import (
	"encoding/json"
	"time"
)

// Version identifies the process bootstrap and conversation-operation protocol.
// Version 2 transports native conversation lines as opaque base64 bytes.
const Version = 3

const BootstrapSocketEnv = "WI_AGENT_DRIVER_BOOTSTRAP_SOCKET"

// StartTimeout is wi's one allowance for an agent's start, from its launch
// until it takes its first message. A busy machine can make each step slow, so
// a driver that bounds a step of its own start gives it no less: what fails a
// start early is the agent exiting or reporting a problem, not a short wait.
const StartTimeout = 2 * time.Minute

type Mode string

const (
	ModeTUI      Mode = "tui"
	ModeHeadless Mode = "headless"
)

type Conversation struct {
	ID      string `json:"id"`
	Locator string `json:"locator"`
	Format  string `json:"format"`
}

type Runtime struct {
	ID                string `json:"id"`
	WorkItemID        string `json:"work_item_id"`
	Mode              Mode   `json:"mode"`
	CWD               string `json:"cwd"`
	ControlSocketPath string `json:"control_socket_path"`
	EventSocketPath   string `json:"event_socket_path"`
	LogPath           string `json:"log_path,omitempty"`
}

type LaunchRequest struct {
	ProtocolVersion int               `json:"protocol_version"`
	Driver          string            `json:"driver"`
	Agent           string            `json:"agent"`
	Runtime         Runtime           `json:"runtime"`
	Conversation    Conversation      `json:"conversation"`
	Config          json.RawMessage   `json:"config"`
	Environment     map[string]string `json:"environment,omitempty"`
	Skills          []Skill           `json:"skills,omitempty"`
	// AppendSystemPrompt is host-supplied text, not a replacement system prompt
	// or a conversation message. Empty means no host-provided addition.
	AppendSystemPrompt string `json:"append_system_prompt,omitempty"`
	// ProjectTrusted authorizes project-local agent resources for this launch.
	// The host sets it only after verifying a registered repository worktree.
	ProjectTrusted bool `json:"project_trusted,omitempty"`
}

type Capabilities struct {
	LiveContent   bool `json:"live_content,omitempty"`
	IdleGuard     bool `json:"idle_guard,omitempty"`
	ImageInput    bool `json:"image_input,omitempty"`
	BundledSkills bool `json:"bundled_skills,omitempty"`
	NativeTUI     bool `json:"native_tui"`
	Headless      bool `json:"headless"`
	Streaming     bool `json:"streaming"`
	Prompt        bool `json:"prompt"`
	Steering      bool `json:"steering"`
	FollowUp      bool `json:"follow_up"`
	Cancel        bool `json:"cancel"`
	Monitor       bool `json:"monitor"`
	// Control names the runtime's control channel: "structured" when commands
	// are delivered and acknowledged by the driver, "emulated" when the driver
	// can only type into a terminal UI. Older drivers omit it.
	Control string `json:"control,omitempty"`
	// Settings lists the profile settings this runtime can change while it
	// runs, through CommandSet.
	Settings []string `json:"settings,omitempty"`
	// Answer says the runtime answers the agent's questions through
	// CommandAnswer, as well as wherever the agent shows them natively.
	Answer bool `json:"answer,omitempty"`
}

const (
	ControlStructured = "structured"
	ControlEmulated   = "emulated"
)

type Hello struct {
	ProtocolVersion int    `json:"protocol_version"`
	Driver          string `json:"driver"`
	DriverVersion   string `json:"driver_version,omitempty"`
}

type Ready struct {
	ProtocolVersion int          `json:"protocol_version"`
	Capabilities    Capabilities `json:"capabilities"`
	BackendPath     string       `json:"backend_path,omitempty"`
	BackendVersion  string       `json:"backend_version,omitempty"`
	Error           string       `json:"error,omitempty"`
}
