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
	// Secrets reads the values of the daemon's secrets, by the variables to
	// set from them.
	Secrets func(map[string]string) (map[string]string, error)
	// VerifyFirst names further drivers that are Unverified, for tests.
	VerifyFirst map[string]bool
}

// builtIns are the names of wi's own drivers, but host.
var builtIns = []string{sandbox.Seatbelt, sandbox.Bwrap, container.Docker, container.Apple, ssh.Name, kubernetes.Name}

// native returns wi's own driver of that name, if there is one for this
// platform and the configuration names no command for it.
func (r *Registry) native(name string) slotprotocol.Driver {
	if _, configured := r.Commands[name]; configured {
		return nil
	}
	path := ""
	for _, entry := range r.environment("") {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			path = value
		}
	}
	switch name {
	case sandbox.Seatbelt, sandbox.Bwrap:
		d := sandbox.NewSeatbelt(r.SandboxDir)
		if name == sandbox.Bwrap {
			d = sandbox.NewBwrap(r.SandboxDir)
		}
		if d.OS != runtime.GOOS {
			return nil
		}
		d.SearchPath, d.Protected = path, r.Protected
		return d
	case container.Docker, container.Apple:
		// Apple's container runs only on macOS.
		if name == container.Apple && runtime.GOOS != "darwin" {
			return nil
		}
		d, _ := container.New(name)
		d.SearchPath = path
		return d
	case ssh.Name:
		return ssh.Driver{SearchPath: path}
	case kubernetes.Name:
		return kubernetes.Driver{SearchPath: path}
	}
	return nil
}

// BuiltIn reports one of wi's own drivers: what it says of its isolation is
// wi's word. Any other driver's is that of the executable the operator
// configured.
func (r *Registry) BuiltIn(name string) bool { return name == "host" || r.native(name) != nil }

// Unverified reports a driver whose isolation has not been verified on a
// real host by wi's own tests: bwrap, written and unit-tested but never run
// on Linux by its author. A profile on it claims isolation only once the
// placement doctor's checks pass on this host, when the profile is saved.
func (r *Registry) Unverified(name string) bool {
	if r.VerifyFirst[name] {
		return true
	}
	return name == sandbox.Bwrap && r.Sandbox(name)
}

// Sandbox reports a built-in driver that encloses its processes on this
// host: it shares the host's sockets and isolates.
func (r *Registry) Sandbox(name string) bool {
	backend, err := r.Driver(name, nil, nil, "")
	return err == nil && backend.sandbox()
}

type Backend struct {
	Native  slotprotocol.Driver
	Client  *slotdriver.Client
	Config  json.RawMessage
	Command []string
}

func (b *Backend) sandbox() bool {
	if b.Native == nil {
		return false
	}
	c := b.Native.Describe().Capabilities
	return c.Sockets && c.Isolation != "none"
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
	for _, name := range builtIns {
		if r.native(name) != nil {
			names = append(names, name)
		}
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
	if len(pinnedCommand) == 0 {
		if d := r.native(name); d != nil {
			return &Backend{Native: d, Config: config}, nil
		}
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
	sent, env, err := r.withSecrets(name, config, env)
	if err != nil {
		return nil, err
	}
	client := &slotdriver.Client{Driver: name, Path: command[0], Args: command[1:], Env: env, Config: sent}
	return &Backend{Client: client, Config: config, Command: command}, nil
}

// withSecrets takes the secrets a configuration names out of it, and adds
// their values to the environment of the driver's process.
func (r *Registry) withSecrets(name string, config json.RawMessage, env []string) (json.RawMessage, []string, error) {
	sent, named, err := slotprotocol.SplitSecrets(config)
	if err != nil {
		return nil, nil, fmt.Errorf("slot driver %q: %w", name, err)
	}
	if len(named) == 0 {
		return config, env, nil
	}
	if r.Secrets == nil {
		return nil, nil, fmt.Errorf("slot driver %q takes a secret, and this daemon has no secret store", name)
	}
	variables := map[string]string{}
	for setting, secret := range named {
		variables[slotprotocol.SecretVariable(setting)] = secret
	}
	values, err := r.Secrets(variables)
	if err != nil {
		return nil, nil, fmt.Errorf("slot driver %q: %w", name, err)
	}
	for variable, value := range values {
		env = append(env, variable+"="+value)
	}
	return sent, env, nil
}

// checkSecrets refuses a secret setting given as a value, which anyone who
// may view the profile would read, and a secret given to another setting,
// which its driver would not know to look for.
func checkSecrets(driver string, config map[string]any, encoded json.RawMessage, settings []slotprotocol.Setting) error {
	_, named, err := slotprotocol.SplitSecrets(encoded)
	if err != nil {
		return err
	}
	secret := map[string]bool{}
	for _, setting := range settings {
		if !setting.Secret {
			continue
		}
		secret[setting.Name] = true
		if _, given := config[setting.Name]; given && named[setting.Name] == "" {
			return fmt.Errorf("the setting %s of slot driver %q is a secret: store the value with wi secret set, and name it with --set-secret %s=NAME", setting.Name, driver, setting.Name)
		}
	}
	for setting, name := range named {
		if !secret[setting] {
			return fmt.Errorf("the setting %s of slot driver %q takes no secret", setting, driver)
		}
		if !model.ValidSecretName(name) {
			return fmt.Errorf("the setting %s names the invalid secret %q", setting, name)
		}
	}
	return nil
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
	} else if backend.sandbox() {
		// A shared worktree would give the sandbox the store's hooks and
		// configuration; it is not implemented for sandboxes.
		if p.CheckoutMode != "clone" {
			return nil, description, fmt.Errorf("a %s sandbox holds its own clone; use checkout mode clone", p.Driver)
		}
	} else if description.Capabilities.Isolation != "none" {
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
	if err := checkSecrets(p.Driver, p.Config, config, description.Settings); err != nil {
		return nil, description, err
	}
	if err := backend.Validate(ctx); err != nil {
		return nil, description, err
	}
	return backend, description, nil
}
