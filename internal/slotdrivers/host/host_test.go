package host

import (
	"context"
	"encoding/json"
	"github.com/regb/workitem/internal/testutil"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/slotdrivertest"
	"os"
	"path/filepath"
	"testing"
)

const serveVariable = "WI_TEST_HOST_SLOT_SERVE"

func TestMain(m *testing.M) {
	if os.Getenv(serveVariable) == "1" {
		slotprotocol.Main(context.Background(), Driver{}, os.Args[len(os.Args)-1:])
	}
	os.Exit(testutil.RunIsolatedTests(m.Run))
}
func TestConformance(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(Config{Dir: filepath.Join(t.TempDir(), "slots")})
	slotdrivertest.Run(t, slotdrivertest.Suite{Command: []string{executable}, Config: config, Env: append(os.Environ(), serveVariable+"=1"), MountDir: t.TempDir()})
}
func TestHostDescription(t *testing.T) {
	d := (Driver{}).Describe()
	if d.Name != "host" || d.Kind != "host" || d.Capabilities.Isolation != "none" || !d.Capabilities.Sockets {
		t.Fatalf("description = %+v", d)
	}
}
