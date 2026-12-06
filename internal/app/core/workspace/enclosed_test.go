package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/model"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// An enclosing slot gets wi's variables, the caller's explicit ones, the
// profile's passed ones and the terminal's; nothing else the daemon has.
func TestEnclosedEnvironmentCarriesOnlyWhatIsNamed(t *testing.T) {
	t.Setenv("WI_TEST_PASSED_FROM_DAEMON", "daemon value")
	req := ExecRequest{
		Environment: []string{"WI_ID=item", "HOME=/operator", "SSH_AUTH_SOCK=/agent.sock", "AWS_SECRET_ACCESS_KEY=secret", "TERM=xterm", "COLORTERM=truecolor", "REPO_VAR=repo", "PASSED=given", "malformed"},
		Explicit:    []string{"REPO_VAR"},
	}
	got := EnclosedEnvironment([]string{"PASSED", "WI_TEST_PASSED_FROM_DAEMON", "ABSENT_EVERYWHERE"}, req)
	want := map[string]string{"WI_ID": "item", "TERM": "xterm", "COLORTERM": "truecolor", "REPO_VAR": "repo", "PASSED": "given", "WI_TEST_PASSED_FROM_DAEMON": "daemon value"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("%s: got %q, want %q (%v)", key, got[key], value, got)
		}
	}
}

// Every slot is enclosed unless it says otherwise: a host directory with no
// isolation. Kinds added later are enclosed without being named.
func TestEnclosingUnlessAHostDirectoryWithoutIsolation(t *testing.T) {
	for _, c := range []struct {
		placement *model.Placement
		want      bool
	}{
		{nil, false},
		{&model.Placement{Driver: "host", Kind: "host", Isolation: "none"}, false},
		{&model.Placement{Driver: "directory", Kind: "host", Isolation: "none"}, false},
		{&model.Placement{Driver: "directory", Kind: "host"}, false},
		{&model.Placement{Driver: "seatbelt", Kind: model.SandboxKind, Isolation: "process"}, true},
		{&model.Placement{Driver: "seatbelt", Kind: model.SandboxKind, Isolation: "none"}, true},
		{&model.Placement{Driver: "box", Kind: "container", Isolation: "container"}, true},
		{&model.Placement{Driver: "far", Kind: "remote", Isolation: "none"}, true},
		{&model.Placement{Driver: "vm", Kind: "vm"}, true},
		{&model.Placement{Driver: "custom", Kind: "host", Isolation: "process"}, true},
	} {
		if got := Enclosing(model.WorkspaceClaim{Placement: c.placement}); got != c.want {
			t.Errorf("%+v: %v", c.placement, got)
		}
	}
}

func TestEnclosedExecutablesAreWiAndAnAbsoluteGit(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	self, _ = filepath.EvalSymlinks(self)
	grants := enclosedExecutables("/usr/bin/git")
	if len(grants) != 2 || grants[0] != (slotprotocol.Grant{Path: self, Access: slotprotocol.GrantExecute}) || grants[1] != (slotprotocol.Grant{Path: "/usr/bin/git", Access: slotprotocol.GrantExecute}) {
		t.Fatal(grants)
	}
	// A git found on the slot's own PATH needs no grant.
	if grants := enclosedExecutables("git"); len(grants) != 1 {
		t.Fatal(grants)
	}
}
