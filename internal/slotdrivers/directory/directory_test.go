package directory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/testutil"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/slotdrivertest"
)

const serveVariable = "WI_TEST_DIRSLOT_SERVE"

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
	slotdrivertest.Run(t, slotdrivertest.Suite{
		Command:  []string{executable},
		Config:   config,
		Env:      append(os.Environ(), serveVariable+"=1"),
		MountDir: t.TempDir(),
	})
}

func TestRejectsRelativeDirectory(t *testing.T) {
	if err := (Driver{}).ValidateConfig(context.Background(), json.RawMessage(`{"dir":"slots"}`)); err == nil {
		t.Fatal("a relative directory was accepted")
	}
	if err := (Driver{}).ValidateConfig(context.Background(), json.RawMessage(`{"dir":"/x","extra":1}`)); err == nil {
		t.Fatal("an unknown setting was accepted")
	}
}
