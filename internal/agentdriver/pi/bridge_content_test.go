package pi

import "testing"

func TestTUIBridgeContentAndBusyGuard(t *testing.T) {
	runBridgeScript(t, "bridge_content.mjs", "tui")
}

// A second session_start replaces the TUI bridge's sockets in place: wi
// reads a missing control socket as an inactive runtime, which refused a
// first prompt once.
func TestTUIBridgeReplacesItsSocketsInPlace(t *testing.T) {
	runBridgeScript(t, "bridge_restart.mjs", "tui")
}
