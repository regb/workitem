// Package container holds the built-in slot drivers whose slots are
// containers run by a local CLI: docker (a container) and apple (Apple's
// container, one lightweight VM per container). They share one core; what
// differs between the CLIs is in an engine.
//
// Each slot is one container that idles until wi runs processes in it with
// the CLI's exec. Its sockets are not the host's, so wi reaches the agents in
// it through a slot agent (the relayed transport), and its checkout is a
// clone.
package container

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/regb/workitem/internal/slotdrivers/ttysession"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// Driver names.
const (
	Docker = "docker"
	Apple  = "apple"
)

// Version changes when the drivers' behaviour does.
const Version = "1"

// Root is the directory wi owns in every slot: short, since wi puts Unix
// sockets under it.
const Root = "/wi"

// NetworkNone gives a slot no network of its own: what it reaches, it
// reaches through wi.
const NetworkNone = "none"

// slotCapabilities are the only Linux capabilities of a slot's container:
// root's CAP_CHOWN, which wi uses once to give the slot's user its root
// directory. The slot's user has none.
var slotCapabilities = []string{"--cap-drop", "ALL", "--cap-add", "CAP_CHOWN"}

// pidsLimit bounds the processes of a Docker slot.
const pidsLimit = "4096"

// Config is a placement profile's settings for these drivers.
type Config struct {
	// Image is the container image. It provides sh, git and the agent CLIs
	// the item's agent profiles use, and tmux for terminal agents.
	Image string `json:"image"`
	// Network is the container network; empty means the CLI's default.
	// none gives the slot no network of its own.
	Network string `json:"network,omitempty"`
	// User runs the slot's processes as USER[:GROUP]; empty means the
	// image's user.
	User   string `json:"user,omitempty"`
	CPUs   string `json:"cpus,omitempty"`
	Memory string `json:"memory,omitempty"`
	// Pull is Docker's pull policy: missing (default), always or never.
	Pull string `json:"pull,omitempty"`
	// CLI is the container CLI; empty means the engine's on PATH (docker,
	// or container for apple).
	CLI string `json:"cli,omitempty"`
}

// info is what the drivers read of a container.
type info struct {
	ID     string
	Labels map[string]string
	State  string
}

// engine is what differs between container CLIs.
type engine struct {
	name, kind, isolation, cli string
	mount, pull                bool
	// run starts the arguments of a detached run.
	run []string
	// remove and stop are the arguments before the container.
	remove, stop []string
	// list returns the containers carrying every label in filter.
	list func(ctx context.Context, d Driver, config Config, filter map[string]string) ([]info, error)
	// state is a container's state, "missing" when there is none.
	state func(ctx context.Context, d Driver, config Config, id string) (string, error)
	// nameInUse and missing classify the CLI's errors.
	nameInUse, missing func(stderr string) bool
}

// Driver is one container slot driver.
type Driver struct {
	engine *engine
	// SearchPath is where the CLI is looked for; empty means this process's
	// PATH.
	SearchPath string
}

var _ slotprotocol.Driver = Driver{}

// New returns the built-in driver of that name.
func New(name string) (Driver, bool) {
	switch name {
	case Docker:
		return Driver{engine: dockerEngine}, true
	case Apple:
		return Driver{engine: appleEngine}, true
	}
	return Driver{}, false
}

func (d Driver) Describe() slotprotocol.Description {
	return slotprotocol.Description{Name: d.engine.name, Kind: d.engine.kind, Version: Version, Capabilities: slotprotocol.Capabilities{Isolation: d.engine.isolation, Mount: d.engine.mount, Stop: true, Persistent: true, TTY: true}}
}

func (d Driver) parseConfig(raw json.RawMessage) (Config, error) {
	var config Config
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage(`{}`)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return Config{}, fmt.Errorf("%s slot config: %w", d.engine.name, err)
	}
	if strings.TrimSpace(config.Image) == "" {
		return Config{}, fmt.Errorf("%s slot config: image is required", d.engine.name)
	}
	switch {
	case config.Pull == "":
	case !d.engine.pull:
		return Config{}, fmt.Errorf("%s slot config: pull is not a setting of this driver", d.engine.name)
	case config.Pull != "missing" && config.Pull != "always" && config.Pull != "never":
		return Config{}, fmt.Errorf("%s slot config: pull must be missing, always or never", d.engine.name)
	}
	if config.Network == "host" {
		return Config{}, fmt.Errorf("%s slot config: network host shares the host's network, which a slot never does; use the default, a network of your own, or none", d.engine.name)
	}
	for name, value := range map[string]string{"image": config.Image, "network": config.Network, "user": config.User, "cpus": config.CPUs, "memory": config.Memory, "cli": config.CLI} {
		if strings.HasPrefix(value, "-") || strings.ContainsAny(value, "\x00\n\r") {
			return Config{}, fmt.Errorf("%s slot config: invalid %s %q", d.engine.name, name, value)
		}
	}
	return config, nil
}

func (d Driver) ValidateConfig(_ context.Context, raw json.RawMessage) error {
	_, err := d.parseConfig(raw)
	return err
}

type handle struct {
	Container string `json:"container"`
}

func parseHandle(raw json.RawMessage) (handle, error) {
	var h handle
	if err := json.Unmarshal(raw, &h); err != nil || h.Container == "" || strings.HasPrefix(h.Container, "-") || strings.ContainsAny(h.Container, "\x00\n") {
		return handle{}, fmt.Errorf("invalid container slot handle")
	}
	return h, nil
}

// labelConfig records a hash of the settings a container was created with,
// so a retried create never adopts a slot made from other settings.
const labelConfig = "wi.slot.config"

func configHash(config Config, request slotprotocol.CreateRequest) string {
	config.CLI = ""
	encoded, _ := json.Marshal(struct {
		Config Config
		Mounts []slotprotocol.Mount
	}{config, request.Mounts})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:8])
}

func containerName(slotID string) string { return "wi-" + slotID }

func (d Driver) Create(ctx context.Context, raw json.RawMessage, request slotprotocol.CreateRequest) (slotprotocol.Slot, error) {
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationCreate, Create: &request}).Validate(); err != nil {
		return slotprotocol.Slot{}, err
	}
	config, err := d.parseConfig(raw)
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	if len(request.Mounts) > 0 && !d.engine.mount {
		return slotprotocol.Slot{}, fmt.Errorf("%s slots hold a clone and mount no host paths", d.engine.name)
	}
	found, err := d.find(ctx, config, request.Owner, request.SlotID)
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	if found == nil {
		err = d.runContainer(ctx, config, request)
		if errors.Is(err, errNameInUse) {
			// A concurrent create won the name: adopt its slot below.
			err = nil
		}
		if err != nil {
			return slotprotocol.Slot{}, err
		}
		if found, err = d.find(ctx, config, request.Owner, request.SlotID); err == nil && found == nil {
			err = fmt.Errorf("container %s exists but does not belong to slot %s", containerName(request.SlotID), request.SlotID)
		}
		if err != nil {
			return slotprotocol.Slot{}, err
		}
	}
	if found.Labels[labelConfig] != configHash(config, request) {
		return slotprotocol.Slot{}, fmt.Errorf("slot %s already exists with other settings; destroy it first", request.SlotID)
	}
	h := handle{Container: found.ID}
	if found.State != "running" {
		if _, err := d.cli(ctx, config, nil, "start", h.Container); err != nil {
			return slotprotocol.Slot{}, err
		}
	}
	platform, err := d.platform(ctx, config, h)
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	if err := d.prepareRoot(ctx, config, h); err != nil {
		return slotprotocol.Slot{}, err
	}
	if err := d.gitIdentity(ctx, config, h); err != nil {
		return slotprotocol.Slot{}, err
	}
	encoded, _ := json.Marshal(h)
	return slotprotocol.Slot{Handle: encoded, SlotID: request.SlotID, Platform: platform, Root: Root, Labels: found.Labels}, nil
}

func (d Driver) runContainer(ctx context.Context, config Config, request slotprotocol.CreateRequest) error {
	labels := map[string]string{}
	for key, value := range request.Labels {
		if key != slotprotocol.LabelItem && key != slotprotocol.LabelGeneration {
			labels[key] = value
		}
	}
	labels[slotprotocol.LabelOwner] = request.Owner
	labels[slotprotocol.LabelSlot] = request.SlotID
	labels[labelConfig] = configHash(config, request)
	args := append([]string(nil), d.engine.run...)
	args = append(args, "--name", containerName(request.SlotID))
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "--label", key+"="+labels[key])
	}
	for _, flag := range [][2]string{{"--network", config.Network}, {"--user", config.User}, {"--cpus", config.CPUs}, {"--memory", config.Memory}, {"--pull", config.Pull}} {
		if flag[1] != "" {
			args = append(args, flag[0], flag[1])
		}
	}
	for _, mount := range request.Mounts {
		if strings.ContainsAny(mount.Path, ",=") {
			return fmt.Errorf("%s cannot mount a path containing a comma or '=': %q", d.engine.name, mount.Path)
		}
		spec := "type=bind,source=" + mount.Path + ",target=" + mount.Path
		if mount.ReadOnly {
			spec += ",readonly"
		}
		args = append(args, "--mount", spec)
	}
	// The container only idles; wi runs everything with exec.
	args = append(args, "--entrypoint", "/bin/sh", config.Image, "-c", `trap 'exit 0' TERM INT; while :; do sleep 86400 & wait $!; done`)
	if _, err := d.cli(ctx, config, nil, args...); err != nil {
		var cliErr *cliError
		if errors.As(err, &cliErr) && d.engine.nameInUse(cliErr.stderr) {
			return errNameInUse
		}
		// A run can create the container and then fail to start it. Remove
		// it, so a retry with corrected settings starts afresh; only if it
		// is this slot's, found by its labels.
		if found, findErr := d.find(context.WithoutCancel(ctx), config, request.Owner, request.SlotID); findErr == nil && found != nil {
			_, _ = d.cli(context.WithoutCancel(ctx), config, nil, append(append([]string(nil), d.engine.remove...), found.ID)...)
		}
		return err
	}
	return nil
}

var errNameInUse = errors.New("container name is already in use")

// find returns the owner's container for a slot, or nil.
func (d Driver) find(ctx context.Context, config Config, owner, slotID string) (*info, error) {
	found, err := d.engine.list(ctx, d, config, map[string]string{slotprotocol.LabelOwner: owner, slotprotocol.LabelSlot: slotID})
	if err != nil {
		return nil, err
	}
	if len(found) > 1 {
		return nil, fmt.Errorf("found %d containers for slot %s", len(found), slotID)
	}
	if len(found) == 0 {
		return nil, nil
	}
	return &found[0], nil
}

// systemPath is the PATH of wi's own commands in a slot: system
// directories only, never one the slot's user can write, such as a
// ~/.local/bin an image puts first.
const systemPath = "/usr/sbin:/usr/bin:/sbin:/bin"

// ownExec runs one of wi's own scripts in the container, with /bin/sh and
// systemPath: as root when asRoot, else as the slot's user.
func (d Driver) ownExec(ctx context.Context, config Config, h handle, asRoot bool, script string, args ...string) (string, error) {
	argv := []string{"exec"}
	switch {
	case asRoot:
		argv = append(argv, "--user", "0")
	case config.User != "":
		argv = append(argv, "--user", config.User)
	}
	argv = append(argv, h.Container, "/bin/sh", "-c", "PATH="+systemPath+"; export PATH\n"+script, "sh")
	return d.cli(ctx, config, nil, append(argv, args...)...)
}

func (d Driver) platform(ctx context.Context, config Config, h handle) (slotprotocol.Platform, error) {
	out, err := d.ownExec(ctx, config, h, false, "exec uname -s -m")
	if err != nil {
		return slotprotocol.Platform{}, fmt.Errorf("inspect the slot's platform: %w", err)
	}
	return parsePlatform(out)
}

func parsePlatform(out string) (slotprotocol.Platform, error) {
	fields := strings.Fields(out)
	if len(fields) != 2 {
		return slotprotocol.Platform{}, fmt.Errorf("unexpected uname output %q", strings.TrimSpace(out))
	}
	platform := slotprotocol.Platform{OS: strings.ToLower(fields[0])}
	switch fields[1] {
	case "x86_64", "amd64":
		platform.Arch = "amd64"
	case "aarch64", "arm64":
		platform.Arch = "arm64"
	default:
		platform.Arch = fields[1]
	}
	if err := platform.Validate(); err != nil {
		return slotprotocol.Platform{}, err
	}
	return platform, nil
}

// gitIdentity gives the slot's user the Git identity of the daemon's user:
// user.name and user.email from the host's global configuration, as commits
// in a host worktree carry. Without it, Git in the container guesses one
// from the user and container names and refuses to commit, which fails the
// commit that retains a slot's changes when its item is closed, and the
// agent's own commits. An identity the image or the user already set in the
// slot is kept; an image without Git is left alone.
func (d Driver) gitIdentity(ctx context.Context, config Config, h handle) error {
	name, email := hostGitConfig(ctx, "user.name"), hostGitConfig(ctx, "user.email")
	if name == "" && email == "" {
		return nil
	}
	const script = `command -v git >/dev/null 2>&1 || exit 0
if [ -n "$1" ] && ! git config --global --get user.name >/dev/null; then git config --global user.name "$1" || exit 1; fi
if [ -n "$2" ] && ! git config --global --get user.email >/dev/null; then git config --global user.email "$2" || exit 1; fi`
	if _, err := d.ownExec(ctx, config, h, false, script, name, email); err != nil {
		return fmt.Errorf("give the slot a Git identity: %w", err)
	}
	return nil
}

// hostGitConfig reads key from the host's global Git configuration, or ""
// when it is unset, unreadable or not a single line.
func hostGitConfig(ctx context.Context, key string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "config", "--global", "--get", key).Output()
	value := strings.TrimSpace(string(out))
	if err != nil || strings.ContainsAny(value, "\n\x00") {
		return ""
	}
	return value
}

// prepareRoot gives the exec user a private directory, created as root
// because images rarely let their user write at /.
func (d Driver) prepareRoot(ctx context.Context, config Config, h handle) error {
	ids, err := d.ownExec(ctx, config, h, false, "echo $(id -u):$(id -g)")
	if err != nil {
		return fmt.Errorf("inspect the slot's user: %w", err)
	}
	owner := strings.TrimSpace(ids)
	if !validOwner(owner) {
		return fmt.Errorf("inspect the slot's user: unexpected ids %q", owner)
	}
	// Root has CAP_CHOWN alone: it makes and gives the directory, and its
	// owner sets its mode.
	if _, err := d.ownExec(ctx, config, h, true, `mkdir -p "$1" && chown "$2" "$1"`, Root, owner); err != nil {
		return fmt.Errorf("prepare the slot's root: %w", err)
	}
	if _, err := d.ownExec(ctx, config, h, false, `chmod 700 "$1"`, Root); err != nil {
		return fmt.Errorf("prepare the slot's root: %w", err)
	}
	return nil
}

func (d Driver) Status(ctx context.Context, raw, rawHandle json.RawMessage) (slotprotocol.Status, error) {
	config, err := d.parseConfig(raw)
	if err != nil {
		return slotprotocol.Status{}, err
	}
	h, err := parseHandle(rawHandle)
	if err != nil {
		return slotprotocol.Status{}, err
	}
	state, err := d.engine.state(ctx, d, config, h.Container)
	if err != nil {
		return slotprotocol.Status{}, err
	}
	switch state {
	case "missing":
		return slotprotocol.Status{State: slotprotocol.StateMissing}, nil
	case "running":
		return slotprotocol.Status{State: slotprotocol.StateRunning}, nil
	case "removing", "dead":
		return slotprotocol.Status{State: slotprotocol.StateMissing, Message: "container is " + state}, nil
	default:
		return slotprotocol.Status{State: slotprotocol.StateStopped, Message: "container is " + state}, nil
	}
}

func (d Driver) Start(ctx context.Context, raw, rawHandle json.RawMessage) error {
	return d.simple(ctx, raw, rawHandle, "start")
}

func (d Driver) Stop(ctx context.Context, raw, rawHandle json.RawMessage) error {
	return d.simple(ctx, raw, rawHandle, d.engine.stop...)
}

func (d Driver) Destroy(ctx context.Context, raw, rawHandle json.RawMessage) error {
	config, err := d.parseConfig(raw)
	if err != nil {
		return err
	}
	h, err := parseHandle(rawHandle)
	if err != nil {
		return err
	}
	if _, err := d.cli(ctx, config, nil, append(append([]string(nil), d.engine.remove...), h.Container)...); err != nil && !d.isMissing(err) {
		return err
	}
	return nil
}

func (d Driver) simple(ctx context.Context, raw, rawHandle json.RawMessage, args ...string) error {
	config, err := d.parseConfig(raw)
	if err != nil {
		return err
	}
	h, err := parseHandle(rawHandle)
	if err != nil {
		return err
	}
	_, err = d.cli(ctx, config, nil, append(append([]string(nil), args...), h.Container)...)
	return err
}

func (d Driver) List(ctx context.Context, raw json.RawMessage, owner string) ([]slotprotocol.Slot, error) {
	if strings.TrimSpace(owner) == "" {
		return nil, fmt.Errorf("list requires an owner")
	}
	config, err := d.parseConfig(raw)
	if err != nil {
		return nil, err
	}
	found, err := d.engine.list(ctx, d, config, map[string]string{slotprotocol.LabelOwner: owner})
	if err != nil {
		return nil, err
	}
	slots := []slotprotocol.Slot{}
	for _, c := range found {
		encoded, _ := json.Marshal(handle{Container: c.ID})
		slots = append(slots, slotprotocol.Slot{Handle: encoded, SlotID: c.Labels[slotprotocol.LabelSlot], Root: Root, Labels: c.Labels})
	}
	return slots, nil
}

// envPrefix carries exec variables through the CLI's environment under names
// it ignores; a wrapper in the slot restores their names. Passing HOME or
// DOCKER_HOST directly would reconfigure the CLI itself, and values on its
// command line would be visible to the host's other users.
const envPrefix = "WI_SLOT_ENV_"

// execWrapper restores the request's variables, records the process ID so
// a cancelled exec can be stopped, and becomes the requested process. It
// first drops records of processes that have exited.
const execWrapper = `dir=$1 pidfile=$2; shift 2
user_path=$PATH; PATH=` + systemPath + `
mkdir -p "$dir" 2>/dev/null
for f in "$dir"/*.pid; do [ -f "$f" ] && ! kill -0 "$(cat "$f" 2>/dev/null)" 2>/dev/null && rm -f "$f"; done
echo $$ > "$pidfile"
PATH=$user_path
`

// validOwner accepts numeric UID:GID only.
func validOwner(owner string) bool {
	uid, gid, ok := strings.Cut(owner, ":")
	numeric := func(s string) bool {
		return s != "" && strings.Trim(s, "0123456789") == ""
	}
	return ok && numeric(uid) && numeric(gid)
}

// stopScript ends a cancelled exec's process (its group when it leads
// one), escalating to SIGKILL after a grace period.
const stopScript = `p=$(cat "$1" 2>/dev/null) || exit 0
case $p in ''|*[!0-9]*) exit 0 ;; esac
[ "$p" -gt 1 ] || exit 0
kill -TERM "-$p" 2>/dev/null || kill -TERM "$p" 2>/dev/null || exit 0
i=0; while kill -0 "$p" 2>/dev/null && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done
kill -KILL "-$p" 2>/dev/null || kill -KILL "$p" 2>/dev/null
rm -f "$1"`

// stopGrace bounds how long a cancelled exec may take to end.
const stopGrace = 10 * time.Second

func (d Driver) Exec(ctx context.Context, raw, rawHandle json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationExec, Handle: rawHandle, Exec: &request}).Validate(); err != nil {
		return 0, err
	}
	config, err := d.parseConfig(raw)
	if err != nil {
		return 0, err
	}
	h, err := parseHandle(rawHandle)
	if err != nil {
		return 0, err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return 0, err
	}
	pidDir := Root + "/exec"
	pidFile := pidDir + "/" + hex.EncodeToString(nonce[:]) + ".pid"
	args := []string{"exec", "--interactive"}
	if request.TTY {
		args = append(args, "--tty")
	}
	if config.User != "" {
		args = append(args, "--user", config.User)
	}
	if request.Dir != "" {
		args = append(args, "--workdir", request.Dir)
	}
	keys := make([]string, 0, len(request.Env))
	for key := range request.Env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	script := execWrapper
	// Values travel only in the CLI's environment, never on a command line.
	env := withoutPrefix(os.Environ(), envPrefix)
	if d.SearchPath != "" {
		env = append(withoutPrefix(env, "PATH="), "PATH="+d.SearchPath)
	}
	for _, key := range keys {
		args = append(args, "--env", envPrefix+key)
		env = append(env, envPrefix+key+"="+request.Env[key])
		script += fmt.Sprintf("export %s=\"$%s%s\"; unset %s%s\n", key, envPrefix, key, envPrefix, key)
	}
	argv := request.Argv
	if request.Argv0 != "" {
		// exec -a is not POSIX sh; bash, dash and busybox sh have it.
		script += `a0=$1; shift; exec -a "$a0" "$@"`
		argv = append([]string{request.Argv0}, request.Argv...)
	} else {
		script += `exec "$@"`
	}
	args = append(args, h.Container, "/bin/sh", "-c", script, "sh", pidDir, pidFile)
	args = append(args, argv...)
	cli, err := d.command(config)
	if err != nil {
		return 0, err
	}
	// Not CommandContext: cancellation must stop the process in the slot,
	// which killing the CLI does not do.
	cmd := exec.Command(cli, args...)
	if request.TTY {
		// The CLI relays the terminal's size changes only if it hears of
		// them: a terminal that is no process's yet becomes its own.
		cmd.SysProcAttr = ttysession.Attr(stdio.Stdin)
	}
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.Stdin, stdio.Stdout, stdio.Stderr
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stop := func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopGrace)
		defer cancel()
		_, _ = d.ownExec(stopCtx, config, h, false, stopScript, pidFile)
	}
	select {
	case err = <-done:
		// The CLI may die of the same signal that cancelled ctx: the process
		// in the slot still needs stopping.
		if ctx.Err() != nil {
			stop()
			return 0, ctx.Err()
		}
	case <-ctx.Done():
		stop()
		select {
		case <-done:
		case <-time.After(stopGrace):
			_ = cmd.Process.Kill()
			<-done
		}
		return 0, ctx.Err()
	}
	if request.StopProcessGroup {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopGrace)
		_, _ = d.ownExec(stopCtx, config, h, false, stopScript, pidFile)
		cancel()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		// The CLI reports its own failures (no container, no daemon) with
		// statuses a process could also use, so a nonzero status from a
		// slot that is no longer running is the driver's failure.
		if state, stateErr := d.engine.state(ctx, d, config, h.Container); stateErr != nil {
			return 0, fmt.Errorf("%s exec failed: %w", d.engine.name, stateErr)
		} else if state != "running" {
			return 0, fmt.Errorf("%s exec failed: container is %s", d.engine.name, state)
		}
		return exit.ExitCode(), nil
	}
	return 0, err
}

func withoutPrefix(env []string, prefix string) []string {
	result := make([]string, 0, len(env))
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			result = append(result, entry)
		}
	}
	return result
}

type cliError struct {
	cli    string
	args   []string
	stderr string
	err    error
}

func (e *cliError) Error() string {
	detail := strings.TrimSpace(e.stderr)
	if detail == "" {
		detail = e.err.Error()
	}
	return fmt.Sprintf("%s %s: %s", e.cli, e.args[0], detail)
}

func (e *cliError) Unwrap() error { return e.err }

func (d Driver) isMissing(err error) bool {
	var c *cliError
	return errors.As(err, &c) && d.engine.missing(c.stderr)
}

// command resolves the CLI on the driver's search path.
func (d Driver) command(config Config) (string, error) {
	cli := config.CLI
	if cli == "" {
		cli = d.engine.cli
	}
	if strings.ContainsRune(cli, os.PathSeparator) || d.SearchPath == "" {
		return cli, nil
	}
	for _, dir := range strings.Split(d.SearchPath, string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		candidate := dir + string(os.PathSeparator) + cli
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s slot driver: %s not found on the daemon's PATH", d.engine.name, cli)
}

func (d Driver) cli(ctx context.Context, config Config, stdin []byte, args ...string) (string, error) {
	cli, err := d.command(config)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, cli, args...)
	if d.SearchPath != "" {
		cmd.Env = append(withoutPrefix(os.Environ(), "PATH="), "PATH="+d.SearchPath)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), &cliError{cli: cli, args: args, stderr: stderr.String(), err: err}
	}
	return stdout.String(), nil
}
