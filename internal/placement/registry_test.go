package placement

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/slotdrivers/sandbox"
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

// describingDriver answers describe with the given kind and isolation and
// accepts every configuration.
func describingDriver(t *testing.T, kind, isolation string) *Registry {
	t.Helper()
	root := t.TempDir()
	executable := filepath.Join(root, "driver")
	script := `#!/bin/sh
cat >/dev/null
case "$1" in
describe) printf '{"protocol_version":3,"description":{"name":"described","kind":"` + kind + `","capabilities":{"isolation":"` + isolation + `","mount":true,"sockets":true}}}\n' ;;
*) printf '{"protocol_version":3}\n' ;;
esac
`
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return &Registry{Commands: map[string][]string{"described": {executable}}, Environment: map[string]string{"PATH": os.Getenv("PATH")}, Owner: "owner"}
}

func TestDriverProfileConstraints(t *testing.T) {
	profile := model.PlacementProfile{Name: "driven", Driver: "described", CheckoutMode: "worktree", Isolation: "none", Reuse: "none"}
	if _, _, err := describingDriver(t, "host", "none").Profile(context.Background(), profile); err != nil {
		t.Fatal(err)
	}
	// A driver's slots are reused like the host's worktrees; prepared
	// images are not implemented.
	reused := profile
	reused.Reuse = "slot"
	if _, _, err := describingDriver(t, "host", "none").Profile(context.Background(), reused); err != nil {
		t.Fatalf("driver slot reuse: %v", err)
	}
	reused.Reuse = "image"
	if _, _, err := describingDriver(t, "host", "none").Profile(context.Background(), reused); err == nil {
		t.Fatal("prepared-image reuse accepted")
	}
	// A profile cannot claim more isolation than its driver enforces, even
	// where the model would allow the claim.
	stronger := profile
	stronger.CheckoutMode, stronger.Isolation = "clone", "vm"
	if _, _, err := describingDriver(t, "container", "container").Profile(context.Background(), stronger); err == nil || !strings.Contains(err.Error(), "enforces container") {
		t.Fatalf("stronger isolation than the driver's: %v", err)
	}
	// Slot reuse cannot claim isolation yet; the model no longer decides that.
	isolatedReuse := profile
	isolatedReuse.CheckoutMode, isolatedReuse.Isolation, isolatedReuse.Reuse = "clone", "container", "slot"
	isolatedReuse.Name = "isolated-reuse"
	if err := isolatedReuse.Validate(); err != nil {
		t.Fatalf("the model refuses isolated slot reuse: %v", err)
	}
	if _, _, err := describingDriver(t, "container", "container").Profile(context.Background(), isolatedReuse); err == nil {
		t.Fatal("isolated slot reuse accepted")
	}
}

// The built-in process sandbox of this platform is listed and accepted for
// clone profiles up to process isolation; what it cannot be is refused. A
// configured command of the same name replaces it, and the other
// platform's is not offered.
func TestSandboxProfileConstraints(t *testing.T) {
	name, other := sandbox.Seatbelt, sandbox.Bwrap
	if runtime.GOOS == "linux" {
		name, other = sandbox.Bwrap, sandbox.Seatbelt
	}
	if !model.BuiltInSlotDriver(sandbox.Seatbelt) || !model.BuiltInSlotDriver(sandbox.Bwrap) {
		t.Fatal("the model does not know the built-in sandboxes")
	}
	r := &Registry{HostDir: t.TempDir(), SandboxDir: t.TempDir(), Owner: "owner"}
	if !slices.Contains(r.Names(), name) && runtime.GOOS == "darwin" {
		t.Fatalf("%s not offered: %v", name, r.Names())
	}
	if slices.Contains(r.Names(), other) || r.Enclosing(other) {
		t.Fatalf("%s offered on %s", other, runtime.GOOS)
	}
	if !r.Enclosing(name) {
		t.Skipf("REAL SANDBOX: no built-in sandbox on %s", runtime.GOOS)
	}
	if err := (sandbox.Driver{Name: name, OS: runtime.GOOS}).Available(); err != nil {
		t.Skipf("REAL SANDBOX: %v", err)
	}
	p := model.PlacementProfile{Name: "sandboxed", Driver: name, CheckoutMode: "clone", Reuse: "none", Isolation: "process", Config: map[string]any{"dir": t.TempDir()}}
	backend, description, err := r.Profile(context.Background(), p)
	if err != nil || backend.Native == nil || description.Kind != sandbox.Kind || description.Capabilities.Isolation != "process" {
		t.Fatal(description, err)
	}
	none := p
	none.Isolation = "none"
	if _, _, err := r.Profile(context.Background(), none); err != nil {
		t.Fatal("less isolation than the driver's refused:", err)
	}
	for what, change := range map[string]func(*model.PlacementProfile){
		"worktree":       func(p *model.PlacementProfile) { p.CheckoutMode = "worktree" },
		"container":      func(p *model.PlacementProfile) { p.Isolation = "container" },
		"image reuse":    func(p *model.PlacementProfile) { p.Reuse = "image" },
		"unknown config": func(p *model.PlacementProfile) { p.Config = map[string]any{"dir": t.TempDir(), "mounts": []any{"/"}} },
		"broad read": func(p *model.PlacementProfile) {
			p.Config = map[string]any{"dir": t.TempDir(), "read": []any{"/Users"}}
		},
	} {
		bad := p
		change(&bad)
		if _, _, err := r.Profile(context.Background(), bad); err == nil {
			t.Errorf("%s accepted", what)
		}
	}
	// A configured driver of the same name is an external command.
	r.Commands = map[string][]string{name: {"/missing/driver"}}
	if r.Enclosing(name) {
		t.Fatal("a configured command is still the built-in")
	}
}
