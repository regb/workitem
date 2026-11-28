package contract

import "io"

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
	Argv        []string
	Environment []string
	// Directory is relative to the checkout. Empty means the checkout root.
	Directory      string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Terminal       *TerminalSize
}
