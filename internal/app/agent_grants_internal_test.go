package app

import (
	"testing"

	agentcore "github.com/regb/workitem/internal/app/core/primaryagent"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// An agent in an enclosing slot reaches its runtime socket directory, its
// own credential, its conversation and log, and the API socket: nothing of
// the data root, the coordinator's socket or another runtime.
func TestAgentGrantsAreTheRuntimesOwn(t *testing.T) {
	spec := agentcore.ExecutionSpec{
		ControlSocketPath: "/run/wi/agents/abc123/control.sock",
		EventSocketPath:   "/run/wi/agents/abc123/events.sock",
		CredentialPath:    "/state/wi/runtimes/item/r1/credential",
		ConversationDir:   "/data/wi/items/item/sessions/s1",
		LogPath:           "/state/wi/runtimes/item/r1/runtime.log",
	}
	got := agentGrants(spec, "/run/wi/api.sock")
	want := []slotprotocol.Grant{
		{Path: "/run/wi/agents/abc123", Access: slotprotocol.GrantListen},
		{Path: spec.CredentialPath, Access: slotprotocol.GrantRead},
		{Path: spec.ConversationDir, Access: slotprotocol.GrantWrite},
		{Path: spec.LogPath, Access: slotprotocol.GrantWrite},
		{Path: "/run/wi/api.sock", Access: slotprotocol.GrantConnect},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("grant %d: got %v, want %v", i, got[i], want[i])
		}
	}
	// Sockets in two directories are both listened on; nothing absent is
	// granted.
	split := agentGrants(agentcore.ExecutionSpec{ControlSocketPath: "/a/control.sock", EventSocketPath: "/b/events.sock"}, "")
	if len(split) != 2 || split[0].Path != "/a" || split[1].Path != "/b" {
		t.Fatal(split)
	}
	if none := agentGrants(agentcore.ExecutionSpec{}, ""); len(none) != 0 {
		t.Fatal(none)
	}
}

func TestProfileExecutableIsAbsoluteOnly(t *testing.T) {
	for raw, want := range map[string]string{
		`{"executable":"/usr/local/bin/../bin/claude"}`: "/usr/local/bin/claude",
		`{"executable":"claude"}`:                       "",
		`{}`:                                            "",
		`not json`:                                      "",
	} {
		if got := profileExecutable([]byte(raw)); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}
