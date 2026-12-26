package slotdrivers_test

import (
	"os/exec"
	"strings"
	"testing"
)

const module = "github.com/regb/workitem/"

// The packages drivers are written with depend on nothing of wi's own, and
// the ssh and kubernetes drivers are written with them alone, as a driver
// outside this repository is: what those two cannot do through public
// packages is missing from the contract.
func TestDriversNeedOnlyPublicPackages(t *testing.T) {
	args := []string{"list", "-deps", module + "slotdriver/...", module + "internal/slotdrivers/ssh", module + "internal/slotdrivers/kubernetes"}
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	public := 0
	for _, name := range strings.Fields(string(out)) {
		switch {
		case strings.HasPrefix(name, module+"slotdriver/"):
			public++
		case name == module+"internal/slotdrivers/ssh", name == module+"internal/slotdrivers/kubernetes":
		case strings.HasPrefix(name, module):
			t.Errorf("a driver depends on %s, which others cannot import", name)
		}
	}
	if public < 4 {
		t.Fatalf("listed %d public packages: %s", public, out)
	}
}
