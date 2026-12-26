// Package sandbox holds the process sandbox slot drivers: seatbelt on macOS
// (sandbox-exec) and bwrap on Linux (bubblewrap). Both run every process of
// a slot on the daemon's host under a policy that denies by default and
// grants the slot's own directory, the host paths each exec names, the
// programs it may run (the system's and package managers' by default, or an
// enumerated set) with what they load, and a network rule.
//
// A slot is a directory on the host disk, laid out by the directory driver:
// DIR/SLOT/root is the slot's root, writable inside, holding the checkout,
// home and tmp directories; DIR/SLOT/sandbox holds the driver's own state
// (the resolved executables and the bin directory on the slot's PATH), which
// processes in the slot may read but not write.
package sandbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// Network rules.
const (
	// NetworkNone allows no network beyond the Unix sockets an exec grants.
	NetworkNone = "none"
	// The rules that name ports are Seatbelt's; bwrap filters none.
	//
	// NetworkHTTPS allows name resolution and outbound TCP to port 443 of
	// remote hosts. It is the default: agents reach their providers over
	// HTTPS, and a slot's clone has no remote to fetch from.
	NetworkHTTPS = "https"
	// NetworkOutbound allows outbound TCP and UDP to any port of remote
	// hosts. Inbound connections and the host's own addresses stay denied.
	NetworkOutbound = "outbound"
)

// What a slot may run beyond the executables it names.
const (
	// ExecutablesSystem, the default, lets a slot run every program the
	// system and its package managers hold: the system's directories,
	// /nix/store, Homebrew's, /usr/local, every directory on the daemon's
	// PATH outside the home directory, and each program of the PATH
	// directories inside it, one by one.
	ExecutablesSystem = "system"
	// ExecutablesListed lets a slot run DefaultExecutables and the
	// profile's executables only.
	ExecutablesListed = "listed"
)

// DefaultExecutables are resolved on the daemon's PATH when a slot is
// created: the shells, Git, and the base tools wi's own scripts and an
// agent's shell commands use. A name not found is left out.
var DefaultExecutables = []string{
	"sh", "bash", "zsh", "git",
	"cat", "head", "tail", "mkdir", "mv", "rm", "cp", "ln", "ls", "chmod", "touch", "mktemp",
	"env", "printf", "echo", "test", "true", "false", "pwd", "sleep", "date", "uname", "id",
	"grep", "sed", "awk", "find", "xargs", "wc", "sort", "uniq", "tr", "cut", "diff", "tee",
	"dirname", "basename", "readlink", "realpath", "which",
}

// Config is a sandbox profile's settings. Every path is absolute; the
// driver resolves symbolic links before it writes a policy.
type Config struct {
	// Dir holds the slots. Keep it short: wi's sockets do not live under
	// it, but tools started in a slot may put theirs in its tmp directory.
	Dir string `json:"dir"`
	// Executables are added to DefaultExecutables: names looked up on the
	// daemon's PATH, or absolute paths. Each may be run, with what it loads.
	Executables []string `json:"executables,omitempty"`
	// ExecutablesDefault is what a slot may run besides: system (the
	// default) or listed.
	ExecutablesDefault string `json:"executables_default,omitempty"`
	// Read and Write are further host paths the slot may read, or read and
	// write: a file exactly, a directory and what is under it.
	Read  []string `json:"read,omitempty"`
	Write []string `json:"write,omitempty"`
	// Home maps paths in the slot's home directory to host files, linked
	// there when the slot is created: an agent's login, for example. Each
	// target is readable; list it in Write too when the agent updates it.
	Home map[string]string `json:"home,omitempty"`
	// Environment adds variables to every process in the slot. {root},
	// {home} and {tmp} expand to the slot's directories. Not for secrets:
	// profile settings are visible to anyone who may view the profile.
	Environment map[string]string `json:"environment,omitempty"`
	// Network is none, https (the default) or outbound.
	Network string `json:"network,omitempty"`
	// Localhost lets processes serve and connect to ports of this machine,
	// as tests with a local server do. The ports are the host's: every
	// server on it is reachable, one that trusts local callers among them,
	// such as wi web on a port. Off by default. A bwrap slot has a loopback
	// of its own without it, and shares the host's network with it.
	Localhost bool `json:"localhost,omitempty"`
	// Connect are the host's Unix sockets a slot may connect to, such as
	// Nix's daemon. What serves one acts outside the sandbox.
	Connect []string `json:"connect,omitempty"`
	// ExecSlot lets processes run executables from the slot's own
	// directory: built tests, scripts in the checkout, a package manager's
	// tools. They run under the same policy as any other program. On by
	// default, except with executables_default listed.
	ExecSlot *bool `json:"exec_slot,omitempty"`
	// Terminals lets a TUI agent's private tmux create pseudo-terminals;
	// no other exec ever may. On by default; false refuses TUI agents in
	// the slot. While allowed, that tmux may open terminal devices created
	// after its exec started, the user's among them (Seatbelt matches them
	// by pattern): a limit of process isolation with a TUI agent.
	Terminals *bool `json:"terminals,omitempty"`
}

// settings describes Config to the people who write profiles.
var settings = []slotprotocol.Setting{
	{Name: "dir", Type: slotprotocol.TypeString, Description: "The directory holding the slots; keep it short"},
	{Name: "executables", Type: slotprotocol.TypeList, Description: "Programs the slot may run besides: names on PATH, or absolute paths"},
	{Name: "executables_default", Type: slotprotocol.TypeString, Description: "Whether the slot runs all of the system's programs or only those listed", Values: []string{ExecutablesSystem, ExecutablesListed}},
	{Name: "read", Type: slotprotocol.TypeList, Description: "Host paths the slot may read"},
	{Name: "write", Type: slotprotocol.TypeList, Description: "Host paths the slot may read and write"},
	{Name: "home", Type: slotprotocol.TypeMap, Description: "Paths in the slot's home, each linked to a host file"},
	{Name: "environment", Type: slotprotocol.TypeMap, Description: "Variables of every process in the slot; not for secrets"},
	{Name: "network", Type: slotprotocol.TypeString, Description: "What the slot may connect to (default https)", Values: []string{NetworkNone, NetworkHTTPS, NetworkOutbound}},
	{Name: "localhost", Type: slotprotocol.TypeBoolean, Description: "Lets processes serve and reach ports of this machine, other local servers included (default false)"},
	{Name: "connect", Type: slotprotocol.TypeList, Description: "Unix sockets of the host the slot may connect to, such as Nix's daemon"},
	{Name: "exec_slot", Type: slotprotocol.TypeBoolean, Description: "Lets processes run programs from the slot itself, such as built tests (default true, false with listed)"},
	{Name: "terminals", Type: slotprotocol.TypeBoolean, Description: "Lets agents run in a terminal (default true)"},
}

var environmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
var homeName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// SystemExecutables reports whether a slot may run the system's and package
// managers' programs, the default.
func (c Config) SystemExecutables() bool { return c.ExecutablesDefault != ExecutablesListed }

// ExecSlotAllowed reports whether a slot may run programs from its own
// directory: by default, where it may run the system's.
func (c Config) ExecSlotAllowed() bool {
	if c.ExecSlot == nil {
		return c.SystemExecutables()
	}
	return *c.ExecSlot
}

// TerminalsAllowed reports whether a TUI agent's private tmux may create
// pseudo-terminals, on by default.
func (c Config) TerminalsAllowed() bool { return c.Terminals == nil || *c.Terminals }

// ParseConfig decodes and validates settings. Unknown fields are refused.
func ParseConfig(raw json.RawMessage, defaultDir string) (Config, error) {
	var c Config
	if len(bytes.TrimSpace(raw)) > 0 && string(bytes.TrimSpace(raw)) != "null" {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&c); err != nil {
			return c, fmt.Errorf("sandbox config: %w", err)
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return c, fmt.Errorf("sandbox config: trailing JSON data")
		}
	}
	if c.Dir == "" {
		c.Dir = defaultDir
	}
	if err := c.Validate(); err != nil {
		return c, err
	}
	c.Dir = filepath.Clean(c.Dir)
	return c, nil
}

// Validate checks settings without touching the file system.
func (c Config) Validate() error {
	if !absolute(c.Dir) {
		return fmt.Errorf("sandbox config: dir must be an absolute path")
	}
	if len(c.Executables) > 64 || len(c.Read) > 64 || len(c.Write) > 64 || len(c.Connect) > 64 || len(c.Home) > 64 || len(c.Environment) > 64 {
		return fmt.Errorf("sandbox config: at most 64 entries per setting")
	}
	switch c.ExecutablesDefault {
	case "", ExecutablesSystem, ExecutablesListed:
	default:
		return fmt.Errorf("sandbox config: executables_default must be %s or %s", ExecutablesSystem, ExecutablesListed)
	}
	for _, name := range c.Executables {
		if name == "" || strings.ContainsRune(name, 0) || (strings.ContainsRune(name, '/') && !absolute(name)) {
			return fmt.Errorf("sandbox config: executable %q must be a name or an absolute path", name)
		}
	}
	for _, list := range [][]string{c.Read, c.Write, c.Connect} {
		for _, path := range list {
			if err := grantablePath(path); err != nil {
				return err
			}
		}
	}
	for name, target := range c.Home {
		parts := strings.Split(name, "/")
		for _, part := range parts {
			if !homeName.MatchString(part) || part == "." || part == ".." {
				return fmt.Errorf("sandbox config: home entry %q must be a relative path of plain names", name)
			}
		}
		if err := grantablePath(target); err != nil {
			return err
		}
	}
	for name, value := range c.Environment {
		if !environmentName.MatchString(name) || strings.HasPrefix(name, "WI_") || strings.ContainsRune(value, 0) {
			return fmt.Errorf("sandbox config: invalid environment variable %q", name)
		}
	}
	switch c.Network {
	case "", NetworkNone, NetworkHTTPS, NetworkOutbound:
	default:
		return fmt.Errorf("sandbox config: network must be none, https or outbound")
	}
	return nil
}

// NetworkRule is the effective network setting.
func (c Config) NetworkRule() string {
	if c.Network == "" {
		return NetworkHTTPS
	}
	return c.Network
}

func absolute(path string) bool {
	return filepath.IsAbs(path) && !strings.ContainsRune(path, 0) && filepath.Clean(path) == path && path != "/"
}

// grantablePath refuses what would make a policy meaningless: the root and
// top-level directories, which hold every user's files.
func grantablePath(path string) error {
	if !absolute(path) {
		return fmt.Errorf("sandbox config: path %q must be absolute and clean", path)
	}
	if strings.Count(path, "/") < 2 {
		return fmt.Errorf("sandbox config: path %q is too broad to grant", path)
	}
	return nil
}

// sortedKeys returns a map's keys in order, for deterministic policies.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
