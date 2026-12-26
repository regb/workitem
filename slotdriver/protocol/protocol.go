// Package slotprotocol defines the versioned contract between wi and slot
// drivers: executables that create, run commands in, and destroy the
// environments (slots) items are placed in. It has no dependencies on wi's
// internal packages so drivers may import it directly.
//
// A driver is invoked as COMMAND... OPERATION. Every operation except exec
// reads one JSON Request on stdin and writes one JSON Response on stdout.
// exec reads its Request from file descriptor RequestFD to end of file, then
// closes it so the process in the slot does not inherit it; the driver's own
// stdin, stdout and stderr become those of the process in the slot, and the
// driver exits with that process's status, or ExitDriverFailure when the
// driver itself fails. A process exiting with 255 is therefore
// indistinguishable from a driver failure, as with ssh. The request carries
// the process's whole environment, which an agent's can make larger than an
// environment variable or argument may be, so it is not passed in either.
//
// wi cancels an operation by sending SIGTERM to the driver's process group,
// then SIGKILL after a grace period. On SIGTERM an exec driver stops the
// process in the slot (platform CLIs such as docker exec do not), then exits.
//
// stop ends every process running in the slot, those its execs left in the
// background included, and keeps the slot's files; exec is refused until
// start. wi hands a slot from one item to the next only between a stop and a
// start, so it reuses the slots of a driver only when that driver declares
// both the persistent and the stop capability (Capabilities.Reusable). Any
// other driver gets a new slot for each claim, destroyed at its release.
package slotprotocol

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Version identifies this contract, and is the newest version this package
// speaks. Version 3 moved the exec request from an environment variable to
// RequestFD.
//
// wi and a driver need not be of the same build. A driver answers describe
// whatever version the request has, and lists in it the versions it speaks;
// wi then sends the newest that both do. A request of any other version is
// refused, never misread. What wi adds to the contract without a new version
// is a field a driver may ignore, or one it may leave out.
const Version = 3

// Versions are the versions this package speaks, oldest first.
var Versions = []int{Version}

// Speaks reports a version among Versions.
func Speaks(version int) bool { return slices.Contains(Versions, version) }

// RequestFD is the file descriptor carrying the exec Request, whose stdin is
// the process stream.
const RequestFD = 3

// MaxRequest bounds a request, including an exec request and its environment.
const MaxRequest = 4 << 20

// ExitDriverFailure is the exit status of a driver that failed before or
// around running the requested process, like ssh's.
const ExitDriverFailure = 255

const (
	OperationDescribe       = "describe"
	OperationConfigValidate = "config.validate"
	OperationCreate         = "create"
	OperationStatus         = "status"
	OperationStart          = "start"
	OperationStop           = "stop"
	OperationDestroy        = "destroy"
	OperationList           = "list"
	OperationExec           = "exec"
)

// Operations lists every operation in the order drivers document them.
var Operations = []string{OperationDescribe, OperationConfigValidate, OperationCreate, OperationStatus, OperationStart, OperationStop, OperationDestroy, OperationList, OperationExec}

// Slot states reported by status. Missing is a normal answer, not an error.
const (
	StateRunning = "running"
	StateStopped = "stopped"
	StateMissing = "missing"
)

// Labels wi asks drivers to attach to a slot, so list and create can find it
// again after a crash between creating it and recording its handle.
const (
	LabelOwner      = "wi.owner"
	LabelSlot       = "wi.slot"
	LabelItem       = "wi.item"
	LabelGeneration = "wi.generation"
	// LabelRepository names the repository whose claim reserved the slot,
	// so collection can hold back that repository's claims while it checks
	// and destroys the slot. A slot without it holds back every repository.
	LabelRepository = "wi.repository"
)

type Capabilities struct {
	// Sockets: host-visible Unix sockets can be shared with the slot.
	Sockets bool `json:"sockets,omitempty"`
	// Isolation names the boundary the driver enforces. Host drivers use none.
	Isolation string `json:"isolation"`
	// Mount: the driver can make host paths visible at the same absolute
	// path inside the slot (a shared filesystem).
	Mount bool `json:"mount,omitempty"`
	// Stop: the driver can stop a slot, which ends every process running in
	// it and keeps its files, and start it again.
	Stop bool `json:"stop,omitempty"`
	// Persistent: slots survive the daemon and the host restarting.
	Persistent bool `json:"persistent,omitempty"`
	// TTY: exec can allocate a terminal.
	TTY bool `json:"tty,omitempty"`
}

// Reusable reports a driver whose slots can serve one claim after another:
// they persist, and stopping one ends what the previous claim left running.
func (c Capabilities) Reusable() bool { return c.Persistent && c.Stop }

type Description struct {
	Name         string       `json:"name"`
	Version      string       `json:"version,omitempty"`
	Capabilities Capabilities `json:"capabilities"`
	// Protocols are the versions of this contract the driver speaks. Serve
	// fills them in; empty means the version of the response.
	Protocols []int `json:"protocols,omitempty"`
	// Settings are the keys of a profile's configuration the driver takes.
	Settings []Setting `json:"settings,omitempty"`
}

// Mount asks for a host path to appear at the same path in the slot.
type Mount struct {
	Path     string `json:"path"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

type CreateRequest struct {
	// SlotID is wi's stable identity for the slot. Create is idempotent by it:
	// a retry returns the slot already created for this ID.
	SlotID string `json:"slot_id"`
	Owner  string `json:"owner"`
	ItemID string `json:"item_id,omitempty"`
	// Generation and ItemID are optional context for older integrations.
	// Slot identity and labels must not depend on an item or claim generation.
	Generation uint64            `json:"generation,omitempty"`
	Mounts     []Mount           `json:"mounts,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

// Platform names an operating system and architecture with Go's names.
type Platform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// Validate accepts only the platforms wi builds for: a slot reports its
// own, and wi names files after it.
func (p Platform) Validate() error {
	switch {
	case p.OS != "linux" && p.OS != "darwin":
		return fmt.Errorf("unsupported slot operating system %q: wi runs on linux and darwin", p.OS)
	case p.Arch != "amd64" && p.Arch != "arm64":
		return fmt.Errorf("unsupported slot architecture %q: wi runs on amd64 and arm64", p.Arch)
	}
	return nil
}

type Slot struct {
	// Handle is the driver's opaque reference. wi stores it and passes it
	// back unchanged.
	Handle   json.RawMessage `json:"handle"`
	SlotID   string          `json:"slot_id,omitempty"`
	Platform Platform        `json:"platform"`
	// Root is an absolute directory in the slot, writable by exec, that wi
	// owns for its files. Keep it short: wi puts Unix sockets under it, and
	// socket addresses are limited to about 100 bytes.
	Root string `json:"root"`
	// Address says where the slot is, for people: a container's name, a
	// machine's. Empty for one on wi's own host with no name of its own.
	Address string            `json:"address,omitempty"`
	Labels  map[string]string `json:"labels,omitempty"`
}

type Status struct {
	Address string `json:"address,omitempty"`
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

type ExecRequest struct {
	Argv []string `json:"argv"`
	// Argv0 overrides argv[0] as seen by the child, for login shells.
	Argv0 string `json:"argv0,omitempty"`
	// StopProcessGroup kills descendants after the foreground command exits.
	StopProcessGroup bool `json:"stop_process_group,omitempty"`
	// Env sets variables for the process only. Drivers must not expose
	// values on a command line visible to other users of the host.
	Env map[string]string `json:"env,omitempty"`
	Dir string            `json:"dir,omitempty"`
	TTY bool              `json:"tty,omitempty"`
	// Terminals: the process creates pseudo-terminals, as a TUI agent's
	// private tmux does. A driver that encloses its processes allows them
	// only then; one that encloses nothing ignores it.
	Terminals bool `json:"terminals,omitempty"`
	// Grants name host paths outside the slot that this process, and only
	// this process, needs: an agent's runtime sockets, its credential file,
	// the daemon's public socket. A driver that encloses its processes
	// allows exactly these on top of its own policy; a driver that encloses
	// nothing ignores them. Paths are absolute and resolved by wi.
	Grants []Grant `json:"grants,omitempty"`
}

// Grant accesses.
const (
	// GrantRead allows reading a file, or a directory and what is under it.
	GrantRead = "read"
	// GrantWrite allows reading and writing, creating and removing.
	GrantWrite = "write"
	// GrantConnect allows connecting to one Unix socket.
	GrantConnect = "connect"
	// GrantListen allows write access and creating, accepting and
	// connecting to Unix sockets under a directory.
	GrantListen = "listen"
	// GrantExecute allows reading and running one executable, with what it
	// needs to load. Enclosing drivers put it on the process's PATH under
	// its base name.
	GrantExecute = "execute"
)

// Grant is one host path a process may reach, and how.
type Grant struct {
	Path   string `json:"path"`
	Access string `json:"access"`
}

type Request struct {
	ProtocolVersion int             `json:"protocol_version"`
	Operation       string          `json:"operation"`
	Config          json.RawMessage `json:"config,omitempty"`
	Handle          json.RawMessage `json:"handle,omitempty"`
	Owner           string          `json:"owner,omitempty"`
	Create          *CreateRequest  `json:"create,omitempty"`
	Exec            *ExecRequest    `json:"exec,omitempty"`
}

type Response struct {
	ProtocolVersion int          `json:"protocol_version"`
	Error           string       `json:"error,omitempty"`
	Description     *Description `json:"description,omitempty"`
	Slot            *Slot        `json:"slot,omitempty"`
	Status          *Status      `json:"status,omitempty"`
	Slots           []Slot       `json:"slots,omitempty"`
}

// Validate checks the shape of a request before a driver acts on it.
func (r Request) Validate() error {
	if r.Operation != OperationDescribe && !Speaks(r.ProtocolVersion) {
		return fmt.Errorf("slot protocol %d is not one of %v", r.ProtocolVersion, Versions)
	}
	switch r.Operation {
	case OperationDescribe:
	case OperationConfigValidate:
	case OperationCreate:
		if r.Create == nil {
			return fmt.Errorf("create request is missing")
		}
		if err := ValidSlotID(r.Create.SlotID); err != nil {
			return err
		}
		if strings.TrimSpace(r.Create.Owner) == "" || strings.ContainsRune(r.Create.Owner, 0) {
			return fmt.Errorf("create requires an owner")
		}
		for _, m := range r.Create.Mounts {
			if !strings.HasPrefix(m.Path, "/") || strings.ContainsRune(m.Path, 0) {
				return fmt.Errorf("mount path %q is not absolute", m.Path)
			}
		}
	case OperationStatus, OperationStart, OperationStop, OperationDestroy:
		if !validHandle(r.Handle) {
			return fmt.Errorf("%s requires a slot handle", r.Operation)
		}
	case OperationList:
		if strings.TrimSpace(r.Owner) == "" || strings.ContainsRune(r.Owner, 0) {
			return fmt.Errorf("list requires an owner")
		}
	case OperationExec:
		if !validHandle(r.Handle) {
			return fmt.Errorf("exec requires a slot handle")
		}
		if r.Exec == nil || len(r.Exec.Argv) == 0 {
			return fmt.Errorf("exec requires a command")
		}
		if r.Exec.Argv[0] == "" {
			return fmt.Errorf("exec requires a nonempty executable")
		}
		for _, arg := range append(append([]string(nil), r.Exec.Argv...), r.Exec.Dir, r.Exec.Argv0) {
			if strings.ContainsRune(arg, 0) {
				return fmt.Errorf("exec argument or directory contains NUL")
			}
		}
		if r.Exec.Dir != "" && !strings.HasPrefix(r.Exec.Dir, "/") {
			return fmt.Errorf("exec directory must be absolute")
		}
		if len(r.Exec.Grants) > MaxGrants {
			return fmt.Errorf("exec carries more than %d grants", MaxGrants)
		}
		for _, grant := range r.Exec.Grants {
			if err := grant.Validate(); err != nil {
				return err
			}
		}
		for key, value := range r.Exec.Env {
			if strings.ContainsRune(value, 0) {
				return fmt.Errorf("environment value contains NUL")
			}
			if !validEnvName(key) {
				return fmt.Errorf("invalid environment variable name %q", key)
			}
		}
	default:
		return fmt.Errorf("unknown slot operation %q", r.Operation)
	}
	return nil
}

// MaxGrants bounds the grants of one exec.
const MaxGrants = 64

// Validate checks a grant's shape: an absolute, clean path and a known access.
func (g Grant) Validate() error {
	if !strings.HasPrefix(g.Path, "/") || strings.ContainsRune(g.Path, 0) || path.Clean(g.Path) != g.Path || g.Path == "/" {
		return fmt.Errorf("grant path %q must be absolute, clean and not the root", g.Path)
	}
	switch g.Access {
	case GrantRead, GrantWrite, GrantConnect, GrantListen, GrantExecute:
		return nil
	}
	return fmt.Errorf("grant for %q has unknown access %q", g.Path, g.Access)
}

// ValidSlotID accepts IDs safe to use in container names, labels and paths.
func ValidSlotID(id string) error {
	if id == "" || len(id) > 64 {
		return fmt.Errorf("slot ID must be 1 to 64 characters")
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return fmt.Errorf("slot ID %q may contain only lowercase letters, digits and '-'", id)
		}
	}
	return nil
}

func validHandle(raw json.RawMessage) bool {
	return json.Valid(raw) && strings.TrimSpace(string(raw)) != "null"
}

func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, c := range name {
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
