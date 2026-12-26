// Package ssh holds the built-in slot driver whose slots are directories of
// a remote machine reached with the OpenSSH client.
//
// The driver isolates nothing: a slot's processes are the remote user's, and
// reach what that user reaches. It keeps slots apart by their directories,
// and finds a slot's processes by a variable it sets in each. The host's
// sockets are not the slot's, so wi reaches the agents in it through a slot
// agent (the relayed transport), and its checkout is a clone.
//
// Commands reach the remote machine as a script on the client's stdin, never
// on a command line: an agent's environment holds secrets, and the remote
// machine's other users see its processes' arguments.
package ssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/regb/workitem/slotdriver/posixslot"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// Name is the driver's name.
const Name = "ssh"

// Version changes when the driver's behaviour does.
const Version = "1"

// DirVariable is set in every process of a slot to the slot's directory: it
// is how the slot's processes are found again when it is stopped (see
// slotProcesses).
const DirVariable = "WI_SLOT_DIR"

const (
	// defaultRoot holds the slots, under the remote user's home.
	defaultRoot = ".wi-slots"
	// maxSlotRoot bounds a slot's root, under which wi puts Unix sockets:
	// their addresses are limited to about 100 bytes.
	maxSlotRoot = 68
	// connectTimeout bounds connecting, the key exchange included.
	connectTimeout = 10
)

// Config is a placement profile's settings for this driver.
type Config struct {
	// Host is the machine: a name, an address, or an alias of the user's
	// OpenSSH configuration.
	Host string `json:"host"`
	// Port is the server's port; zero means OpenSSH's choice.
	Port int `json:"port,omitempty"`
	// User is the remote user; empty means OpenSSH's choice.
	User string `json:"user,omitempty"`
	// IdentityFile is the private key to authenticate with; empty means
	// OpenSSH's choice, the user's SSH agent included.
	IdentityFile string `json:"identity_file,omitempty"`
	// KnownHosts is the file holding the host's key; empty means the
	// user's. The host's key is always checked, never added.
	KnownHosts string `json:"known_hosts,omitempty"`
	// SSHConfig replaces the user's OpenSSH configuration.
	SSHConfig string `json:"ssh_config,omitempty"`
	// Root is the directory holding the slots on the remote machine; empty
	// means ~/.wi-slots.
	Root string `json:"root,omitempty"`
	// Options are further OpenSSH client options, KEY=VALUE, among those of
	// allowedOptions.
	Options []string `json:"options,omitempty"`
	// SSH is the client; empty means ssh on PATH.
	SSH string `json:"ssh,omitempty"`
}

// settings describes Config to the people who write profiles.
var settings = []slotprotocol.Setting{
	{Name: "host", Type: slotprotocol.TypeString, Description: "The machine: a name, an address, or an alias of the OpenSSH configuration", Required: true},
	{Name: "port", Type: slotprotocol.TypeInteger, Description: "The server's port"},
	{Name: "user", Type: slotprotocol.TypeString, Description: "The remote user"},
	{Name: "identity_file", Type: slotprotocol.TypeString, Description: "The private key to authenticate with"},
	{Name: "known_hosts", Type: slotprotocol.TypeString, Description: "The file holding the host's key"},
	{Name: "ssh_config", Type: slotprotocol.TypeString, Description: "Replaces the user's OpenSSH configuration"},
	{Name: "root", Type: slotprotocol.TypeString, Description: "The directory holding the slots on the machine (default ~/.wi-slots)"},
	{Name: "options", Type: slotprotocol.TypeList, Description: "Further OpenSSH client options, KEY=VALUE"},
	{Name: "ssh", Type: slotprotocol.TypeString, Description: "The client (default ssh on PATH)"},
}

// allowedOptions are the OpenSSH options a profile may set, in lower case:
// how to reach and authenticate the host. None runs a command here, forwards
// anything, or weakens the check of the host's key.
var allowedOptions = map[string]bool{
	"addressfamily": true, "bindaddress": true, "bindinterface": true, "casignaturealgorithms": true,
	"certificatefile": true, "ciphers": true, "compression": true, "connectionattempts": true, "connecttimeout": true,
	"globalknownhostsfile": true, "hostkeyalgorithms": true, "hostkeyalias": true, "hostname": true,
	"identitiesonly": true, "identityagent": true, "ipqos": true, "kexalgorithms": true, "macs": true,
	"preferredauthentications": true, "proxyjump": true, "pubkeyacceptedalgorithms": true, "rekeylimit": true,
	"serveralivecountmax": true, "serveraliveinterval": true, "tcpkeepalive": true,
}

// Driver is the ssh slot driver.
type Driver struct {
	// SearchPath is where the client is looked for; empty means this
	// process's PATH.
	SearchPath string
	// unshared connects for each command alone, for tests.
	unshared bool
}

var _ slotprotocol.Driver = Driver{}

func (d Driver) Describe() slotprotocol.Description {
	return slotprotocol.Description{Name: Name, Version: Version, Settings: settings, Capabilities: slotprotocol.Capabilities{Isolation: "none", Stop: true, Persistent: true, TTY: true}}
}

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9_\[:][A-Za-z0-9_.:%\[\]-]*$`)
var userPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@+\\-]*$`)

func parseConfig(raw json.RawMessage) (Config, error) {
	var config Config
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage(`{}`)
	}
	fail := func(format string, args ...any) (Config, error) {
		return Config{}, fmt.Errorf("ssh slot config: "+format, args...)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return fail("%w", err)
	}
	switch {
	case config.Host == "":
		return fail("host is required")
	case !hostPattern.MatchString(config.Host):
		return fail("invalid host %q; give the user and the port as settings of their own", config.Host)
	case config.Port < 0 || config.Port > 65535:
		return fail("invalid port %d", config.Port)
	case config.User != "" && !userPattern.MatchString(config.User):
		return fail("invalid user %q", config.User)
	}
	for name, value := range map[string]string{"identity_file": config.IdentityFile, "known_hosts": config.KnownHosts, "ssh_config": config.SSHConfig, "root": config.Root} {
		if value == "" {
			continue
		}
		// OpenSSH expands % in some file names, and splits known_hosts
		// lists at spaces.
		if !path.IsAbs(value) || path.Clean(value) != value || value == "/" || strings.ContainsAny(value, "\x00\n\r\"%$") {
			return fail("%s must be a clean absolute path without quotes, %% or $: %q", name, value)
		}
	}
	if strings.ContainsAny(config.SSH, "\x00\n\r") || strings.HasPrefix(config.SSH, "-") {
		return fail("invalid ssh %q", config.SSH)
	}
	for _, option := range config.Options {
		key, value, ok := strings.Cut(option, "=")
		if !ok || value == "" || strings.ContainsAny(option, "\x00\n\r") {
			return fail("option %q is not KEY=VALUE", option)
		}
		if !allowedOptions[strings.ToLower(key)] {
			return fail("option %s is not one a profile may set", key)
		}
	}
	return config, nil
}

func (d Driver) ValidateConfig(_ context.Context, raw json.RawMessage) error {
	_, err := parseConfig(raw)
	return err
}

// arguments are the client's options for a connection, without the host.
func (c Config) arguments() []string {
	args := []string{"-o", "LogLevel=ERROR"}
	if c.SSHConfig != "" {
		args = append(args, "-F", c.SSHConfig)
	}
	option := func(entry string) { args = append(args, "-o", entry) }
	// OpenSSH keeps the first value it is given of an option: what a slot
	// relies on comes first, then the profile's, then defaults.
	for _, entry := range []string{
		"BatchMode=yes", "StrictHostKeyChecking=yes", "UpdateHostKeys=no", "ForwardAgent=no", "ForwardX11=no",
		"ClearAllForwardings=yes", "PermitLocalCommand=no", "RemoteCommand=none", "EscapeChar=none", "Tunnel=no",
	} {
		option(entry)
	}
	if c.Port != 0 {
		args = append(args, "-p", strconv.Itoa(c.Port))
	}
	if c.User != "" {
		args = append(args, "-l", c.User)
	}
	if c.IdentityFile != "" {
		args = append(args, "-i", c.IdentityFile)
	}
	if c.KnownHosts != "" {
		option(`UserKnownHostsFile="` + c.KnownHosts + `"`)
	}
	for _, entry := range c.Options {
		option(entry)
	}
	if c.IdentityFile != "" {
		option("IdentitiesOnly=yes")
	}
	for _, entry := range []string{"ConnectTimeout=" + strconv.Itoa(connectTimeout), "ServerAliveInterval=5", "ServerAliveCountMax=3"} {
		option(entry)
	}
	return args
}

// handle is a slot's directory on the remote machine.
type handle struct {
	Dir string `json:"dir"`
}

func parseHandle(raw json.RawMessage) (handle, error) {
	var h handle
	if err := json.Unmarshal(raw, &h); err != nil || !h.valid() {
		return handle{}, fmt.Errorf("invalid ssh slot handle")
	}
	return h, nil
}

func (h handle) valid() bool {
	return path.IsAbs(h.Dir) && path.Clean(h.Dir) == h.Dir && path.Dir(h.Dir) != "/" && slotprotocol.ValidSlotID(path.Base(h.Dir)) == nil && !strings.ContainsAny(h.Dir, "\x00\n\r")
}

// root is the slot's root: what wi owns in the slot, apart from the
// driver's own files.
func (h handle) root() string { return h.Dir + "/w" }

// remote is argv as the command OpenSSH gives the remote user's shell.
func remote(argv []string) string { return "exec " + posixslot.QuoteAll(argv) }

// answerMark starts the output of the driver's own scripts. Anything before
// it was printed by the remote user's shell startup files, which would
// corrupt every command's output.
const answerMark = "wi-ssh-slot"

// connectionError is a failure of the client itself: the machine could not
// be reached, or refused the connection.
type connectionError struct {
	host, detail string
}

func (e *connectionError) Error() string {
	detail := e.detail
	if detail == "" {
		detail = "the connection failed"
	}
	return fmt.Sprintf("ssh %s: %s", e.host, detail)
}

// run runs one of the driver's own scripts with args, and returns what it
// printed.
func (d Driver) run(ctx context.Context, config Config, stdin io.Reader, script string, args ...string) (string, error) {
	line := posixslot.OneLine("PATH=" + posixslot.SystemPath + "; export PATH\nset -- " + posixslot.QuoteAll(args) + "\necho " + answerMark + "\n" + script)
	cmd, release, err := d.client(ctx, config, false, remote(posixslot.LineReader))
	if err != nil {
		return "", err
	}
	defer release()
	input := io.Reader(strings.NewReader(line))
	if stdin != nil {
		input = io.MultiReader(input, stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	stop := context.AfterFunc(ctx, func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	defer stop()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := posixslot.Start(cmd, input); err != nil {
		return "", err
	}
	// The kill can miss a client starting as ctx ended.
	if ctx.Err() != nil {
		_ = cmd.Process.Kill()
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	detail := strings.TrimSpace(stderr.String())
	before, answer, found := strings.Cut(stdout.String(), answerMark+"\n")
	if found && strings.TrimSpace(before) != "" {
		return "", fmt.Errorf("ssh %s: the remote user's shell prints output when it starts, which would corrupt that of commands: make its startup files silent when not interactive", config.Host)
	}
	if err != nil {
		var exit *exec.ExitError
		if !found || errors.As(err, &exit) && exit.ExitCode() == slotprotocol.ExitDriverFailure {
			return "", &connectionError{config.Host, detail}
		}
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("ssh %s: %s", config.Host, detail)
	}
	if !found {
		return "", fmt.Errorf("ssh %s: the remote user's shell did not run the command", config.Host)
	}
	return answer, nil
}

// createScript makes slot $2 of owner $3 with labels $4 under the root $1,
// or finds it, and starts it. $5 and $6 are the Git identity.
const createScript = `set -e
umask 077
root=$1
case $root in '') root=$HOME/` + defaultRoot + ` ;; esac
mkdir -p "$root"
root=$(cd "$root" && pwd -P)
d=$root/$2
if mkdir "$d" 2>/dev/null; then :; elif [ ! -d "$d" ]; then echo "cannot create $d" >&2; exit 1; fi
if [ ! -f "$d/owner" ]; then
  printf '%s\n' "$4" > "$d/labels.$$"; mv -f "$d/labels.$$" "$d/labels.json"
  printf '%s\n' "$3" > "$d/owner.$$"
  ln "$d/owner.$$" "$d/owner" 2>/dev/null || [ -f "$d/owner" ]
  rm -f "$d/owner.$$"
fi
[ "$(cat "$d/owner")" = "$3" ] || { echo "slot $2 exists and belongs to another owner" >&2; exit 1; }
mkdir -p "$d/w" "$d/exec"
rm -f "$d/stopped"
(
  set +e
  set -- "$5" "$6"
` + posixslot.GitIdentityScript + `
) || { echo "cannot set the slot user's Git identity" >&2; exit 1; }
printf '%s\n' "$d"
uname -s -m
cat "$d/labels.json"`

func (d Driver) Create(ctx context.Context, raw json.RawMessage, request slotprotocol.CreateRequest) (slotprotocol.Slot, error) {
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationCreate, Create: &request}).Validate(); err != nil {
		return slotprotocol.Slot{}, err
	}
	config, err := parseConfig(raw)
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	if len(request.Mounts) > 0 {
		return slotprotocol.Slot{}, fmt.Errorf("ssh slots hold a clone and mount no host paths")
	}
	if strings.ContainsAny(request.Owner, "\n\r") {
		return slotprotocol.Slot{}, fmt.Errorf("invalid slot owner %q", request.Owner)
	}
	labels := map[string]string{}
	for key, value := range request.Labels {
		if key != slotprotocol.LabelItem && key != slotprotocol.LabelGeneration {
			labels[key] = value
		}
	}
	labels[slotprotocol.LabelOwner] = request.Owner
	labels[slotprotocol.LabelSlot] = request.SlotID
	encoded, err := json.Marshal(labels)
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	name, email := posixslot.HostGitIdentity(ctx)
	out, err := d.run(ctx, config, nil, createScript, config.Root, request.SlotID, request.Owner, string(encoded), name, email)
	if err != nil {
		return slotprotocol.Slot{}, fmt.Errorf("create slot %s: %w", request.SlotID, err)
	}
	lines := strings.SplitN(out, "\n", 3)
	if len(lines) != 3 {
		return slotprotocol.Slot{}, fmt.Errorf("create slot %s: unexpected answer %q", request.SlotID, out)
	}
	h := handle{Dir: lines[0]}
	if !h.valid() || path.Base(h.Dir) != request.SlotID {
		return slotprotocol.Slot{}, fmt.Errorf("create slot %s: unexpected directory %q", request.SlotID, h.Dir)
	}
	platform, err := posixslot.ParsePlatform(lines[1])
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	stored := map[string]string{}
	if err := json.Unmarshal([]byte(lines[2]), &stored); err != nil {
		return slotprotocol.Slot{}, fmt.Errorf("create slot %s: read its labels: %w", request.SlotID, err)
	}
	rawHandle, _ := json.Marshal(h)
	if len(h.root()) > maxSlotRoot {
		_ = d.Destroy(context.WithoutCancel(ctx), raw, rawHandle)
		return slotprotocol.Slot{}, fmt.Errorf("the slot's directory %s is too long for the Unix sockets wi puts in it: set root to a shorter directory", h.Dir)
	}
	return slotprotocol.Slot{Handle: rawHandle, SlotID: request.SlotID, Platform: platform, Root: h.root(), Address: config.Host, Labels: stored}, nil
}

func (d Driver) Status(ctx context.Context, raw, rawHandle json.RawMessage) (slotprotocol.Status, error) {
	config, h, err := parse(raw, rawHandle)
	if err != nil {
		return slotprotocol.Status{}, err
	}
	out, err := d.run(ctx, config, nil, `if [ ! -f "$1/owner" ]; then echo missing; elif [ -e "$1/stopped" ]; then echo stopped; else echo running; fi`, h.Dir)
	if err != nil {
		return slotprotocol.Status{}, err
	}
	switch state := strings.TrimSpace(out); state {
	case slotprotocol.StateRunning, slotprotocol.StateStopped, slotprotocol.StateMissing:
		return slotprotocol.Status{State: state, Address: config.Host}, nil
	default:
		return slotprotocol.Status{}, fmt.Errorf("ssh %s: unexpected slot state %q", config.Host, state)
	}
}

func parse(raw, rawHandle json.RawMessage) (Config, handle, error) {
	config, err := parseConfig(raw)
	if err != nil {
		return Config{}, handle{}, err
	}
	h, err := parseHandle(rawHandle)
	return config, h, err
}

func (d Driver) Start(ctx context.Context, raw, rawHandle json.RawMessage) error {
	config, h, err := parse(raw, rawHandle)
	if err != nil {
		return err
	}
	_, err = d.run(ctx, config, nil, `[ -f "$1/owner" ] || { echo "slot is missing" >&2; exit 1; }
rm -f "$1/stopped"`, h.Dir)
	return err
}

func (d Driver) Stop(ctx context.Context, raw, rawHandle json.RawMessage) error {
	config, h, err := parse(raw, rawHandle)
	if err != nil {
		return err
	}
	_, err = d.run(ctx, config, nil, `[ -f "$1/owner" ] || { echo "slot is missing" >&2; exit 1; }
`+stopSlotScript, h.Dir)
	return err
}

// Destroy moves the slot away before removing it, so that one interrupted
// leaves no half slot; the next removes what is left.
func (d Driver) Destroy(ctx context.Context, raw, rawHandle json.RawMessage) error {
	config, h, err := parse(raw, rawHandle)
	if err != nil {
		return err
	}
	_, err = d.run(ctx, config, nil, `gone=$2
if [ -d "$1" ] && [ ! -f "$1/owner" ]; then echo "$1 is not a slot" >&2; exit 1; fi
(
`+stopSlotScript+`) || exit 1
remove() { rm -rf "$gone" 2>/dev/null || { chmod -R u+rwX "$gone" 2>/dev/null; rm -rf "$gone"; }; }
remove || exit 1
[ -d "$1" ] || exit 0
mv "$1" "$gone" && remove`, h.Dir, path.Dir(h.Dir)+"/.gone-"+path.Base(h.Dir))
	return err
}

func (d Driver) List(ctx context.Context, raw json.RawMessage, owner string) ([]slotprotocol.Slot, error) {
	if strings.TrimSpace(owner) == "" {
		return nil, fmt.Errorf("list requires an owner")
	}
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	out, err := d.run(ctx, config, nil, `root=$1
case $root in '') root=$HOME/`+defaultRoot+` ;; esac
cd "$root" 2>/dev/null || exit 0
root=$(pwd -P)
for f in */owner; do
  [ -f "$f" ] && [ "$(cat "$f")" = "$2" ] || continue
  printf '%s\n' "$root/${f%/owner}"; cat "${f%/owner}/labels.json"
done
exit 0`, config.Root, owner)
	if err != nil {
		return nil, err
	}
	slots := []slotprotocol.Slot{}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	for i := 0; i+1 < len(lines); i += 2 {
		h := handle{Dir: lines[i]}
		labels := map[string]string{}
		if !h.valid() || json.Unmarshal([]byte(lines[i+1]), &labels) != nil {
			return nil, fmt.Errorf("ssh %s: unexpected slot %q", config.Host, lines[i])
		}
		encoded, _ := json.Marshal(h)
		slots = append(slots, slotprotocol.Slot{Handle: encoded, SlotID: path.Base(h.Dir), Root: h.root(), Address: config.Host, Labels: labels})
	}
	return slots, nil
}

// guard refuses an exec in a slot that is missing or stopped.
func (h handle) guard() string {
	return `[ -f ` + posixslot.Quote(h.Dir+"/owner") + ` ] || { echo "the slot is missing" >&2; return 1; }
[ ! -e ` + posixslot.Quote(h.Dir+"/stopped") + ` ] || { echo "the slot is stopped" >&2; return 1; }`
}

func (d Driver) Exec(ctx context.Context, raw, rawHandle json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationExec, Handle: rawHandle, Exec: &request}).Validate(); err != nil {
		return 0, err
	}
	config, h, err := parse(raw, rawHandle)
	if err != nil {
		return 0, err
	}
	return d.exec(config, h, request, stdio).Run(ctx)
}

func (d Driver) exec(config Config, h handle, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) posixslot.Exec {
	request.Env = maps.Clone(request.Env)
	if request.Env == nil {
		request.Env = map[string]string{}
	}
	request.Env[DirVariable] = h.Dir
	dir := request.Dir
	if dir == "" {
		dir = h.root()
	}
	return posixslot.Exec{
		Request: request, Stdio: stdio,
		Records: h.Dir + "/exec", Guard: h.guard(), Dir: dir,
		Client: func(ctx context.Context, argv []string) (*exec.Cmd, func(), error) {
			return d.client(ctx, config, request.TTY, remote(argv))
		},
		Script: func(ctx context.Context, stdin io.Reader, script string, args ...string) (string, error) {
			return d.run(ctx, config, stdin, script, args...)
		},
		Failure: func(status int, stderr string) error {
			if status == slotprotocol.ExitDriverFailure {
				return &connectionError{config.Host, stderr}
			}
			return nil
		},
		KeepStderr: true,
		// The connection may be what broke.
		ClientGrace: time.Second,
	}
}

// client prepares the OpenSSH client running command on the machine, over a
// shared connection when there is one. Call release once it exited.
func (d Driver) client(ctx context.Context, config Config, tty bool, command string) (cmd *exec.Cmd, release func(), err error) {
	client, err := d.path(config)
	if err != nil {
		return nil, nil, err
	}
	args := config.arguments()
	socket, release := "", func() {}
	if !d.unshared {
		if socket, release, err = d.connect(ctx, client, config); err != nil {
			return nil, nil, err
		}
	}
	if socket == "" {
		socket = "none"
	}
	// A client the shared connection refuses connects by itself.
	args = append(args, "-o", "ControlMaster=no", "-o", "ControlPath="+socket)
	if tty {
		args = append(args, "-tt")
	} else {
		args = append(args, "-T")
	}
	// Not CommandContext: a cancelled exec first stops its process in the
	// slot, which killing the client does not do.
	cmd = exec.Command(client, append(args, "--", config.Host, command)...)
	cmd.Env = d.environment()
	return cmd, release, nil
}

func (d Driver) path(config Config) (string, error) {
	client := config.SSH
	if client == "" {
		client = "ssh"
	}
	return posixslot.Client(Name, client, d.SearchPath)
}

func (d Driver) environment() []string {
	if d.SearchPath == "" {
		return os.Environ()
	}
	return append(posixslot.WithoutPrefix(os.Environ(), "PATH="), "PATH="+d.SearchPath)
}
