// Package placement resolves trusted slot drivers and pins their invocation.
package placement

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/slotdriver"
	"github.com/regb/workitem/internal/slotdrivers/container"
	"github.com/regb/workitem/internal/slotdrivers/host"
	"github.com/regb/workitem/internal/slotdrivers/kubernetes"
	"github.com/regb/workitem/internal/slotdrivers/sandbox"
	"github.com/regb/workitem/internal/slotdrivers/ssh"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// Registry is daemon-owned configuration. Driver processes are trusted operator
// code, never commands selected by repository contents.
type Registry struct {
	Commands    map[string][]string
	Environment map[string]string
	HostDir     string
	// SandboxDir holds the built-in sandbox drivers' slots when a profile
	// names no directory.
	SandboxDir string
	// Protected are host paths no sandbox profile setting may grant: the
	// user's home and wi's own directories.
	Protected sandbox.Protected
	Owner     string
	// VerifyFirst names further drivers that are Unverified, for tests.
	VerifyFirst map[string]bool
}

// sandboxDriver returns the built-in process sandbox driver of that name
// for this platform, if there is one: seatbelt on macOS, bwrap on Linux.
func (r *Registry) sandboxDriver(name string) (sandbox.Driver, bool) {
	if _, configured := r.Commands[name]; configured {
		return sandbox.Driver{}, false
	}
	var d sandbox.Driver
	switch name {
	case sandbox.Seatbelt:
		d = sandbox.NewSeatbelt(r.SandboxDir)
	case sandbox.Bwrap:
		d = sandbox.NewBwrap(r.SandboxDir)
	default:
		return d, false
	}
	for _, entry := range r.environment("") {
		if path, ok := strings.CutPrefix(entry, "PATH="); ok {
			d.SearchPath = path
		}
	}
	d.Protected = r.Protected
	return d, d.OS == runtime.GOOS
}

// containerDriver returns the built-in container driver of that name,
// docker or apple, unless the configuration names a command for it.
func (r *Registry) containerDriver(name string) (container.Driver, bool) {
	if _, configured := r.Commands[name]; configured {
		return container.Driver{}, false
	}
	d, ok := container.New(name)
	if !ok {
		return d, false
	}
	for _, entry := range r.environment("") {
		if path, found := strings.CutPrefix(entry, "PATH="); found {
			d.SearchPath = path
		}
	}
	// Apple's container runs only on macOS.
	return d, name != container.Apple || runtime.GOOS == "darwin"
}

// sshDriver returns the built-in ssh driver, unless the configuration names
// a command for it.
func (r *Registry) sshDriver(name string) (ssh.Driver, bool) {
	if _, configured := r.Commands[name]; configured || name != ssh.Name {
		return ssh.Driver{}, false
	}
	d := ssh.Driver{}
	for _, entry := range r.environment("") {
		if path, found := strings.CutPrefix(entry, "PATH="); found {
			d.SearchPath = path
		}
	}
	return d, true
}

// kubernetesDriver returns the built-in kubernetes driver, unless the
// configuration names a command for it.
func (r *Registry) kubernetesDriver(name string) (kubernetes.Driver, bool) {
	if _, configured := r.Commands[name]; configured || name != kubernetes.Name {
		return kubernetes.Driver{}, false
	}
	d := kubernetes.Driver{}
	for _, entry := range r.environment("") {
		if path, found := strings.CutPrefix(entry, "PATH="); found {
			d.SearchPath = path
		}
	}
	return d, true
}

// Unverified reports a driver whose isolation has not been verified on a
// real host by wi's own tests: bwrap, written and unit-tested but never run
// on Linux by its author. A profile on it claims isolation only once the
// placement doctor's checks pass on this host, when the profile is saved.
func (r *Registry) Unverified(name string) bool {
	if r.VerifyFirst[name] {
		return true
	}
	return name == sandbox.Bwrap && r.Enclosing(name)
}

// Enclosing reports a built-in driver that encloses its processes.
func (r *Registry) Enclosing(name string) bool {
	_, ok := r.sandboxDriver(name)
	return ok
}

type Backend struct {
	Native  slotprotocol.Driver
	Client  *slotdriver.Client
	Config  json.RawMessage
	Command []string
}

// Name names the driver in messages.
func (b *Backend) Name() string {
	if b.Client != nil {
		return b.Client.Driver
	}
	return b.Native.Describe().Name
}

func (b *Backend) Describe(ctx context.Context) (slotprotocol.Description, error) {
	if b.Client != nil {
		return b.Client.Describe(ctx)
	}
	return b.Native.Describe(), nil
}
func (b *Backend) Validate(ctx context.Context) error {
	if b.Client != nil {
		return b.Client.ValidateConfig(ctx)
	}
	return b.Native.ValidateConfig(ctx, b.Config)
}
func (b *Backend) Create(ctx context.Context, req slotprotocol.CreateRequest) (slotprotocol.Slot, error) {
	if b.Client != nil {
		return b.Client.Create(ctx, req)
	}
	return b.Native.Create(ctx, b.Config, req)
}
func (b *Backend) Status(ctx context.Context, h json.RawMessage) (slotprotocol.Status, error) {
	if b.Client != nil {
		return b.Client.Status(ctx, h)
	}
	return b.Native.Status(ctx, b.Config, h)
}
func (b *Backend) Start(ctx context.Context, h json.RawMessage) error {
	if b.Client != nil {
		return b.Client.Start(ctx, h)
	}
	return b.Native.Start(ctx, b.Config, h)
}
func (b *Backend) Stop(ctx context.Context, h json.RawMessage) error {
	if b.Client != nil {
		return b.Client.Stop(ctx, h)
	}
	return b.Native.Stop(ctx, b.Config, h)
}
func (b *Backend) Destroy(ctx context.Context, h json.RawMessage) error {
	if b.Client != nil {
		return b.Client.Destroy(ctx, h)
	}
	return b.Native.Destroy(ctx, b.Config, h)
}
func (b *Backend) List(ctx context.Context, owner string) ([]slotprotocol.Slot, error) {
	if b.Client != nil {
		return b.Client.List(ctx, owner)
	}
	return b.Native.List(ctx, b.Config, owner)
}
func (b *Backend) Exec(ctx context.Context, h json.RawMessage, req slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	if b.Client != nil {
		return b.Client.Exec(ctx, h, req, stdio)
	}
	return b.Native.Exec(ctx, b.Config, h, req, stdio)
}

func (r *Registry) Names() []string {
	names := []string{"host"}
	for _, name := range []string{sandbox.Seatbelt, sandbox.Bwrap} {
		if _, ok := r.sandboxDriver(name); ok {
			names = append(names, name)
		}
	}
	for _, name := range []string{container.Docker, container.Apple} {
		if _, ok := r.containerDriver(name); ok {
			names = append(names, name)
		}
	}
	if _, ok := r.sshDriver(ssh.Name); ok {
		names = append(names, ssh.Name)
	}
	if _, ok := r.kubernetesDriver(kubernetes.Name); ok {
		names = append(names, kubernetes.Name)
	}
	for name := range r.Commands {
		if name != "host" {
			names = append(names, name)
		}
	}
	sort.Strings(names[1:])
	return names
}
func (r *Registry) environment(path string) []string {
	env := map[string]string{}
	if r.Environment == nil {
		for _, entry := range os.Environ() {
			key, value, ok := strings.Cut(entry, "=")
			if ok {
				env[key] = value
			}
		}
	} else {
		for k, v := range r.Environment {
			env[k] = v
		}
	}
	if path != "" {
		env["PATH"] = path
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
func (r *Registry) Driver(name string, config json.RawMessage, pinnedCommand []string, path string) (*Backend, error) {
	if name == "host" {
		if len(config) == 0 || string(config) == "null" || string(config) == "{}" {
			config, _ = json.Marshal(map[string]string{"dir": r.HostDir})
		}
		return &Backend{Native: host.Driver{}, Config: config}, nil
	}
	if d, ok := r.sandboxDriver(name); ok && len(pinnedCommand) == 0 {
		return &Backend{Native: d, Config: config}, nil
	}
	if d, ok := r.containerDriver(name); ok && len(pinnedCommand) == 0 {
		return &Backend{Native: d, Config: config}, nil
	}
	if d, ok := r.sshDriver(name); ok && len(pinnedCommand) == 0 {
		return &Backend{Native: d, Config: config}, nil
	}
	if d, ok := r.kubernetesDriver(name); ok && len(pinnedCommand) == 0 {
		return &Backend{Native: d, Config: config}, nil
	}
	command := append([]string(nil), pinnedCommand...)
	if len(command) == 0 {
		command = append(command, r.Commands[name]...)
	}
	if len(command) == 0 {
		return nil, fmt.Errorf("slot driver %q is not configured", name)
	}
	env := r.environment(path)
	executable := command[0]
	if !filepath.IsAbs(executable) {
		search := ""
		for _, entry := range env {
			if strings.HasPrefix(entry, "PATH=") {
				search = strings.TrimPrefix(entry, "PATH=")
			}
		}
		found := ""
		if !strings.ContainsRune(executable, filepath.Separator) {
			for _, dir := range filepath.SplitList(search) {
				candidate := filepath.Join(dir, executable)
				if p, err := exec.LookPath(candidate); err == nil {
					found, _ = filepath.Abs(p)
					break
				}
			}
		}
		if found == "" {
			return nil, fmt.Errorf("slot driver %q executable %q not found on daemon PATH", name, executable)
		}
		command[0] = found
	}
	client := &slotdriver.Client{Driver: name, Path: command[0], Args: command[1:], Env: env, Config: config}
	return &Backend{Client: client, Config: config, Command: command}, nil
}
func (r *Registry) Profile(ctx context.Context, p model.PlacementProfile) (*Backend, slotprotocol.Description, error) {
	config, err := json.Marshal(p.Config)
	if err != nil {
		return nil, slotprotocol.Description{}, err
	}
	backend, err := r.Driver(p.Driver, config, nil, "")
	if err != nil {
		return nil, slotprotocol.Description{}, err
	}
	description, err := backend.Describe(ctx)
	if err != nil {
		return nil, description, err
	}
	// A profile cannot claim more isolation than its driver enforces. The
	// model already keeps shared worktrees at none, whatever the driver.
	if model.IsolationRank(p.Isolation) < 0 || model.IsolationRank(description.Capabilities.Isolation) < 0 || model.IsolationRank(p.Isolation) > model.IsolationRank(description.Capabilities.Isolation) {
		return nil, description, fmt.Errorf("profile claims %s isolation, but slot driver %q enforces %s", p.Isolation, p.Driver, description.Capabilities.Isolation)
	}
	// What is not implemented yet. Later milestones lift these limits.
	// A driver whose slots cannot share the host's sockets is reached
	// through a slot agent (the relayed transport): its slot holds a clone.
	if !description.Capabilities.Sockets {
		if p.CheckoutMode != "clone" {
			return nil, description, fmt.Errorf("slot driver %q cannot share sockets with the host, so its slots hold a clone; use checkout mode clone", p.Driver)
		}
	} else if r.Enclosing(p.Driver) {
		if description.Kind != sandbox.Kind || !description.Capabilities.Sockets {
			return nil, description, fmt.Errorf("slot driver %q does not describe a process sandbox", p.Driver)
		}
		// A shared worktree would give the sandbox the store's hooks and
		// configuration; it is not implemented for sandboxes.
		if p.CheckoutMode != "clone" {
			return nil, description, fmt.Errorf("a %s sandbox holds its own clone; use checkout mode clone", p.Driver)
		}
	} else if p.Isolation != "none" || description.Kind != "host" || description.Capabilities.Isolation != "none" || !description.Capabilities.Sockets {
		return nil, description, fmt.Errorf("only non-isolating host drivers with shared sockets and the built-in sandboxes are supported so far")
	}
	if p.CheckoutMode == "worktree" && !description.Capabilities.Mount {
		return nil, description, fmt.Errorf("a worktree checkout needs a driver that mounts host paths")
	}
	if p.CheckoutMode == "clone" && p.Driver == "host" {
		return nil, description, fmt.Errorf("the host driver's checkout is a worktree of the store; use a slot driver for a clone")
	}
	// A driver whose slots persist has them reused, cleaned at each claim:
	// its processes stopped, wi's files for the previous item removed, its
	// checkout reset. Its home directory and caches carry over: reuse is
	// for items trusted alike, whatever isolation the slot gives the host.
	if p.Driver == "host" && len(p.Config) > 0 {
		return nil, description, fmt.Errorf("host takes no driver settings")
	}
	if err := backend.Validate(ctx); err != nil {
		return nil, description, err
	}
	return backend, description, nil
}
