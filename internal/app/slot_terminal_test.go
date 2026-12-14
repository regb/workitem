package app

import (
	"slices"
	"testing"
)

func TestHostTerminalEnvironmentLeavesWiOut(t *testing.T) {
	got := hostTerminalEnvironment([]string{"HOME=/home/me", "PATH=/bin", "WI_API_SOCKET=/run/wi.sock", "WI_ITEM_CREDENTIAL_FILE=/c", "WI_ID=x", "TMUX=/tmp/t,1,0", "TMUX_PANE=%1", "TERM=dumb", "SHELL=/bin/zsh"})
	want := []string{"HOME=/home/me", "PATH=/bin", "SHELL=/bin/zsh", "TERM=xterm-256color", "COLORTERM=truecolor"}
	if !slices.Equal(got, want) {
		t.Fatalf("environment: %q", got)
	}
}
