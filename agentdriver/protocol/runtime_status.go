package driverprotocol

const EventRuntimeStatus = "runtime.status"

// Status facts are closed vocabularies, never native UI, prompt or error text.
func ValidReadiness(value string) bool {
	switch value {
	case "", "starting", "ready", "busy", "awaiting_confirmation", "waiting_input", "blocked", "stopping":
		return true
	}
	return false
}
func ValidDeliveryState(value string) bool {
	switch value {
	case "", "queued", "submitted", "confirmed", "not_sent", "uncertain", "cancelled":
		return true
	}
	return false
}

// AwaitsAnswer reports a waiting_input reason for a turn paused on a
// question, plan approval or permission prompt that only the operator can
// answer.
func AwaitsAnswer(code string) bool {
	switch code {
	case "question_pending", "plan_approval_pending", "permission_pending":
		return true
	}
	return false
}

func RuntimeReasonText(code string) string {
	switch code {
	case "runtime_stopping":
		return "The agent is stopping"
	case "headless_input_unavailable":
		return "The agent's native input is unavailable; restart before further delivery"
	case "headless_initializing":
		return "Waiting for the agent's native control to initialize"
	case "headless_ready":
		return "The agent's native headless control is ready"
	case "headless_protocol_error":
		return "The agent's headless protocol failed; delivery may be uncertain"
	case "interaction_required":
		return "Interactive approval or user input is unavailable in headless mode"
	case "native_auth_failed":
		return "The agent's login or account access failed; log it in, or choose a model it has a login for"
	case "usage_limit":
		return "Usage limit reached; the turn stopped until it resets"
	case "native_api_failed":
		return "The agent's model or API request failed"
	case "native_turn_interrupted":
		return "The agent's turn was interrupted"
	case "native_queued_cancelled":
		return "The agent cancelled queued input before execution"
	case "native_command_rejected":
		return "The agent rejected or cancelled submitted input"
	case "runtime_starting":
		return "The agent is starting"
	case "session_start_pending":
		return "Waiting for Claude SessionStart; inspect its TUI for setup or disabled hooks"
	case "editor_not_visible":
		return "Claude chat editor is not visible; inspect its TUI"
	case "question_pending":
		return "The agent is waiting for your answer"
	case "plan_approval_pending":
		return "The agent is waiting for plan approval"
	case "permission_pending":
		return "The agent is waiting for permission"
	case "editor_not_empty":
		return "Claude editor contains a draft or dialog; no input sent"
	case "controls_unavailable":
		return "Claude terminal controls are unavailable"
	case "bindings_unavailable":
		return "Claude keybindings cannot be resolved safely"
	case "bindings_changed":
		return "Claude keybindings changed; restart the runtime"
	case "pane_unavailable":
		return "Claude pane inspection failed"
	case "pane_changed":
		return "Claude pane ownership or input state changed"
	case "editor_ready":
		return "Claude chat editor is ready"
	case "execution_pending":
		return "Native prompt received; execution has not yet been observed"
	case "prompt_blocked":
		return "Claude blocked the prompt through a user hook; no model execution"
	case "active_turn":
		return "The agent reports active work"
	case "paste_readback_missing":
		return "Pasted draft was not confirmed; submission shortcut not sent; do not resend automatically"
	case "paste_uncertain":
		return "Paste delivery is uncertain; do not resend automatically"
	case "submission_uncertain":
		return "Submission shortcut delivery is uncertain; do not resend automatically"
	case "submission_interrupted":
		return "Prompt interrupted before native receipt confirmation; do not resend automatically"
	case "confirmation_timeout":
		return "Native submission was not confirmed; do not resend automatically"
	case "abort_uncertain":
		return "Abort delivery is uncertain; do not repeat automatically"
	case "abort_timeout":
		return "Abort settlement was not confirmed; do not repeat automatically"
	case "queued_cancelled":
		return "Queued command cancelled before delivery"
	case "runtime_stopped":
		return "Runtime stopped before command confirmation"
	case "queued_pane_unavailable":
		return "Command queued while Claude pane inspection is retried; inspect the runtime log if it persists"
	case "queued_screen_busy":
		return "Command queued until Claude's screen is free; close the dialog in its terminal"
	case "queued_follow_up":
		return "Command queued until the current turn settles"
	case "queued_startup":
		return "Command queued until the agent is ready"
	case "native_confirmed":
		return "Native prompt receipt or abort settlement confirmed"
	case "command_submitted":
		return "Command submitted; awaiting native confirmation"
	case "delivery_failed":
		return "Terminal delivery failed; inspect the runtime"
	case ReasonSettingApplied:
		return "Runtime setting changed"
	case ReasonSettingRejected:
		return "Runtime refused a setting change"
	case ReasonAbortAccepted:
		return "The agent stopped its turn"
	}
	return ""
}

// Reason codes for the outcome of a set command. A setting change is neither
// agent work nor a runtime failure, so it leaves agent status unchanged.
const (
	ReasonSettingApplied  = "setting_applied"
	ReasonSettingRejected = "setting_rejected"
)

// SettingOutcome reports whether an event settles a set command.
func SettingOutcome(reasonCode string) bool {
	return reasonCode == ReasonSettingApplied || reasonCode == ReasonSettingRejected
}

// ReasonAbortAccepted marks the acceptance of an abort command. It stops work
// rather than starting it, so it never makes the agent busy, even when it
// arrives after the turn settled.
const ReasonAbortAccepted = "abort_accepted"

// QuietOutcome reports an event that settles a command without being agent
// activity: a setting change or an accepted abort.
func QuietOutcome(reasonCode string) bool {
	return SettingOutcome(reasonCode) || reasonCode == ReasonAbortAccepted
}

func ValidReasonCode(code string) bool { return code == "" || RuntimeReasonText(code) != "" }
