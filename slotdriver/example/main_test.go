package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/slotdrivertest"
)

// The test binary serves as the driver's executable when serve is set.
const serve = "EXAMPLE_SLOT_DRIVER_SERVE"

func TestMain(m *testing.M) {
	if os.Getenv(serve) != "" {
		slotprotocol.Main(context.Background(), driver{}, os.Args[1:])
	}
	os.Exit(m.Run())
}

func TestConformance(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "slots")
	settings, _ := json.Marshal(config{Dir: dir})
	slotdrivertest.Run(t, slotdrivertest.Suite{Command: []string{self}, Config: settings, Env: append(os.Environ(), serve+"=1")})
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("the destroyed slot left %v", left)
	}
}
