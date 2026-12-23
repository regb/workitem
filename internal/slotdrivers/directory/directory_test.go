package directory

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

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

// Stopping a slot ends an exec still running in it.
func TestStopEndsARunningExec(t *testing.T) {
	ctx := t.Context()
	d := Driver{}
	config, _ := json.Marshal(Config{Dir: filepath.Join(t.TempDir(), "slots")})
	slot, err := d.Create(ctx, config, slotprotocol.CreateRequest{SlotID: "busy", Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	started, input := io.Pipe()
	done := make(chan int, 1)
	go func() {
		code, _ := d.Exec(ctx, config, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", "echo started; exec sleep 60"}}, slotprotocol.Stdio{Stdout: input})
		done <- code
	}()
	if _, err := io.ReadFull(started, make([]byte, len("started\n"))); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(ctx, config, slot.Handle); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the exec outlived its slot's stop")
	}
	if _, err := d.Exec(ctx, config, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"true"}}, slotprotocol.Stdio{}); err == nil {
		t.Fatal("a stopped slot ran a command")
	}
}
