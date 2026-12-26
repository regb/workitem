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

// Every slot is enclosed unless it says otherwise: one that shares the
// host's sockets and whose driver isolates nothing. What the profile claims
// does not weaken what the driver enforces.
func TestEnclosingUnlessDirectWithoutIsolation(t *testing.T) {
	for _, c := range []struct {
		placement *model.Placement
		want      bool
	}{
		{nil, false},
		{&model.Placement{Driver: "host", Isolation: "none"}, false},
		{&model.Placement{Driver: "directory", Isolation: "none", DriverIsolation: "none", Transport: model.TransportDirect}, false},
		{&model.Placement{Driver: "seatbelt", Isolation: "process", DriverIsolation: "process", Transport: model.TransportDirect}, true},
		{&model.Placement{Driver: "seatbelt", Isolation: "none", DriverIsolation: "process", Transport: model.TransportDirect}, true},
		{&model.Placement{Driver: "docker", Isolation: "container", DriverIsolation: "container", Transport: model.TransportRelayed}, true},
		{&model.Placement{Driver: "docker", Isolation: "none", DriverIsolation: "container", Transport: model.TransportRelayed}, true},
		{&model.Placement{Driver: "ssh", Isolation: "none", DriverIsolation: "none", Transport: model.TransportRelayed}, true},
		// A claim made before the driver's isolation was pinned.
		{&model.Placement{Driver: "seatbelt", Isolation: "none"}, true},
		{&model.Placement{Driver: "ssh", Isolation: "none", Transport: model.TransportRelayed}, true},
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
