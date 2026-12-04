package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// directSlotFixture returns a direct slot whose driver records each exec
// request it reads on the request descriptor, in the returned file, and runs
// nothing.
func directSlotFixture(t *testing.T, kind, isolation string) (*directSlot, string) {
	t.Helper()
	dir := t.TempDir()
	capture := filepath.Join(dir, "request.json")
	driver := filepath.Join(dir, "driver")
	script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = exec ] || exit 1\ncat <&3 > %q\n", capture)
	if err := os.WriteFile(driver, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	claim := model.WorkspaceClaim{ID: "claim", Generation: 1, Path: checkout, HostPath: checkout, Placement: &model.Placement{
		Profile: "captured", Driver: "capture", Kind: kind, Isolation: isolation, CheckoutMode: "worktree", Reuse: "none",
		DriverCommand: []string{driver}, SlotID: "wi-captured", State: "ready", Handle: json.RawMessage(`{"slot":"wi-captured"}`),
	}}
	m := model.Manifest{ID: "item", Checkout: model.Checkout{Claim: &claim}}
	registry := &placement.Registry{Environment: map[string]string{"PATH": os.Getenv("PATH")}, Owner: "installation"}
	slots := NewSlots(&slotGit{}, func(context.Context, contract.ResolveOptions) (model.Manifest, error) { return m, nil }).WithPlacementRegistry(registry)
	slot, err := slots.Slot(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	direct, ok := slot.(*directSlot)
	if !ok {
		t.Fatalf("slot is %T, want a direct slot", slot)
	}
	return direct, capture
}

func capturedRequest(t *testing.T, capture string) slotprotocol.Request {
	t.Helper()
	data, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var request slotprotocol.Request
	if err := json.Unmarshal(data, &request); err != nil {
		t.Fatal(err)
	}
	return request
}

func TestDirectSlotIdentityComesFromItsPlacement(t *testing.T) {
	slot, _ := directSlotFixture(t, "container", "container")
	if slot.Kind() != "container" || slot.Isolation() != "container" {
		t.Fatalf("kind %q isolation %q", slot.Kind(), slot.Isolation())
	}
	if slot.Path() != slot.host.claim.Path || slot.HostPath() != slot.host.claim.HostPath {
		t.Fatal(slot.Path(), slot.HostPath())
	}
}

// Only the variables a request names cross into a driver's slot: none of
// the daemon's when the request has no environment.
func TestDirectSlotExecPassesOnlyExplicitEnvironment(t *testing.T) {
	t.Setenv("WI_DAEMON_ONLY_SECRET", "must not cross")
	slot, capture := directSlotFixture(t, "host", "none")
	if _, err := slot.Exec(t.Context(), ExecRequest{Argv: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	if env := capturedRequest(t, capture).Exec.Env; len(env) != 0 {
		t.Fatalf("nil environment crossed as %v", env)
	}
	if _, err := slot.Exec(t.Context(), ExecRequest{Argv: []string{"true"}, Environment: []string{"ONLY=this"}}); err != nil {
		t.Fatal(err)
	}
	if env := capturedRequest(t, capture).Exec.Env; len(env) != 1 || env["ONLY"] != "this" {
		t.Fatalf("explicit environment crossed as %v", env)
	}
}

// An agent's environment, with a long system prompt and many variables, is
// larger than one environment variable may be.
func TestDirectSlotExecPassesALargeAgentEnvironment(t *testing.T) {
	slot, capture := directSlotFixture(t, "host", "none")
	env := append([]string(nil), os.Environ()...)
	env = append(env, "WI_AGENT_SYSTEM_PROMPT="+strings.Repeat("Follow the repository instructions. ", 6<<10))
	for i := 0; i < 300; i++ {
		env = append(env, fmt.Sprintf("WI_AGENT_SETTING_%d=%s", i, strings.Repeat("x", 512)))
	}
	if _, err := slot.Exec(t.Context(), ExecRequest{Argv: []string{"agent"}, Environment: env}); err != nil {
		t.Fatal(err)
	}
	got := capturedRequest(t, capture).Exec.Env
	if len(got["WI_AGENT_SYSTEM_PROMPT"]) != 36*(6<<10) || len(got["WI_AGENT_SETTING_299"]) != 512 {
		t.Fatalf("environment lost variables: %d entries", len(got))
	}
}
