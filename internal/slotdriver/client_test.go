package slotdriver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/slotdrivers/directory"
	"github.com/regb/workitem/internal/testutil"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

const serveVariable = "WI_TEST_SLOTDRIVER_SERVE"

func TestMain(m *testing.M) {
	if os.Getenv(serveVariable) == "1" {
		slotprotocol.Main(context.Background(), directory.Driver{}, os.Args[len(os.Args)-1:])
	}
	os.Exit(testutil.RunIsolatedTests(m.Run))
}

func client(t *testing.T) Client {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(directory.Config{Dir: filepath.Join(t.TempDir(), "slots")})
	return Client{Driver: "directory", Path: executable, Env: append(os.Environ(), serveVariable+"=1"), Config: config}
}

func TestClientLifecycle(t *testing.T) {
	ctx := context.Background()
	c := client(t)
	description, err := c.Describe(ctx)
	if err != nil || description.Name != directory.Name || !description.Capabilities.Mount {
		t.Fatalf("Describe = %+v, %v", description, err)
	}
	if err := c.ValidateConfig(ctx); err != nil {
		t.Fatal(err)
	}
	slot, err := c.Create(ctx, slotprotocol.CreateRequest{SlotID: "b1", Owner: "me", ItemID: "item", Generation: 2})
	if err != nil {
		t.Fatal(err)
	}
	if slot.Labels[slotprotocol.LabelGeneration] != "" || slot.Labels[slotprotocol.LabelItem] != "" {
		t.Fatalf("labels = %+v", slot.Labels)
	}
	out, err := c.Output(ctx, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", "cat; printf %s \"$X\""}, Env: map[string]string{"X": "!"}}, strings.NewReader("in"))
	if err != nil || string(out) != "in!" {
		t.Fatalf("Output = %q, %v", out, err)
	}
	if _, err := c.Output(ctx, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"false"}}, nil); err == nil || !strings.Contains(err.Error(), "status 1") {
		t.Fatalf("a failing process returned %v", err)
	}
	status, err := c.Status(ctx, slot.Handle)
	if err != nil || status.State != slotprotocol.StateRunning {
		t.Fatalf("Status = %+v, %v", status, err)
	}
	slots, err := c.List(ctx, "me")
	if err != nil || len(slots) != 1 {
		t.Fatalf("List = %+v, %v", slots, err)
	}
	if err := c.Destroy(ctx, slot.Handle); err != nil {
		t.Fatal(err)
	}
	_, err = c.Run(ctx, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"true"}}, nil, nil)
	var execErr *ExecError
	if !errors.As(err, &execErr) || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("exec in a destroyed slot returned %v", err)
	}
}

func TestClientReportsDriverErrors(t *testing.T) {
	c := client(t)
	c.Config = json.RawMessage(`{"dir":"relative"}`)
	err := c.ValidateConfig(context.Background())
	if err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("ValidateConfig = %v", err)
	}
	c.Path = ""
	if _, err := c.Describe(context.Background()); err == nil {
		t.Fatal("a driver without an executable ran")
	}
}
