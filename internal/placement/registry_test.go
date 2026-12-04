package placement

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.RunIsolatedTests(m.Run)) }
func TestHostProfileConstraints(t *testing.T) {
	r := &Registry{HostDir: t.TempDir(), Owner: "owner"}
	p := model.LocalPlacementProfile()
	if _, description, err := r.Profile(context.Background(), p); err != nil || description.Kind != "host" || description.Capabilities.Isolation != "none" {
		t.Fatal(description, err)
	}
	for _, change := range []func(*model.PlacementProfile){func(p *model.PlacementProfile) { p.CheckoutMode = "clone" }, func(p *model.PlacementProfile) { p.Isolation = "vm" }, func(p *model.PlacementProfile) { p.Config = map[string]any{"dir": t.TempDir()} }, func(p *model.PlacementProfile) { p.Reuse = "none" }} {
		bad := p
		change(&bad)
		if _, _, err := r.Profile(context.Background(), bad); err == nil {
			t.Fatal("unsupported host profile accepted", bad)
		}
	}
}
func TestPinnedDriverCommandAndPath(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "driver")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r := &Registry{Commands: map[string][]string{"test": {"driver", "--one"}}, Environment: map[string]string{"PATH": root}}
	b, err := r.Driver("test", json.RawMessage(`{}`), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if b.Command[0] != executable || len(b.Command) != 2 {
		t.Fatal(b.Command)
	}
	r.Commands["test"] = []string{"/missing/new-command"}
	pinned, err := r.Driver("test", b.Config, b.Command, "/pinned/path")
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Command[0] != executable {
		t.Fatal(pinned.Command)
	}
	found := false
	for _, entry := range pinned.Client.Env {
		if entry == "PATH=/pinned/path" {
			found = true
		}
	}
	if !found {
		t.Fatal(pinned.Client.Env)
	}
	if _, err := r.Driver("missing", nil, nil, ""); err == nil {
		t.Fatal("missing driver accepted")
	}
}
