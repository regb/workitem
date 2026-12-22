package contract

import (
	"io"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// CheckoutSnapshot is an immutable capture of a checkout's tracked and
// untracked files, with exclusions retained as review evidence.
type CheckoutSnapshot struct {
	Commit   string `json:"commit"`
	Tree     string `json:"tree"`
	Head     string `json:"head"`
	Detached bool
	Branch   string              `json:"branch"`
	Excluded []SnapshotExclusion `json:"excluded,omitempty"`
}
type SnapshotExclusion struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}
type ReviewPath struct{ Path, Change string }

// TerminalSize requests a pseudo-terminal with the given initial dimensions.
type TerminalSize struct{ Rows, Columns uint16 }
type ExecRequest struct {
	// Joins says that the process only joins what runs in the slot under
	// this claim, which itself refuses a stranger: the claim is not looked up
	// again. The lookup needs the daemon, and a runtime host reaches its
	// agent while the daemon is stopped, or after it was updated and answers
	// only processes of its own build.
	Joins bool
	Argv  []string
	// Argv0 overrides the child's process name, for login shells.
	Argv0       string
	Environment []string
	// Directory is relative to the checkout. Empty means the checkout root.
	Directory string
	// With Terminal, Stdin must implement io.ReadCloser and Close must unblock
	// Read. Exec owns and closes that input after the terminal process exits.
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Terminal       *TerminalSize
	// InheritProcessGroup preserves an existing runtime's controlling terminal
	// and process group. Cancellation kills only the child in this mode.
	InheritProcessGroup bool
	// Session makes the command lead a new session whose controlling
	// terminal is Stdin, a pseudo-terminal the caller holds and resizes: a
	// login shell in a terminal. It comes with InheritProcessGroup, which a
	// slot that does not start the process itself (one that relays it)
	// follows instead. Cancellation kills the session's process group.
	Session bool
	// StopProcessGroup kills descendants when the foreground command ends.
	StopProcessGroup bool
	// Terminals: the process creates pseudo-terminals, as a TUI agent's
	// private tmux does. An enclosing slot allows them only then.
	Terminals bool
	// Grants name host paths outside the slot that this process needs: an
	// agent's runtime sockets and credential, the daemon's public socket. A
	// slot that encloses its processes allows exactly these on top of its
	// own policy; other slots ignore them.
	Grants []slotprotocol.Grant
	// Explicit names variables of Environment the caller set on purpose.
	// Into an enclosing slot cross only these, wi's own WI_* variables, the
	// profile's passed variables, and TERM and COLORTERM, which describe the
	// caller's terminal. The rest is the environment the caller inherited.
	Explicit []string
}
