package workspace

import (
	"context"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/placement"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/workspacefiles"
)

// Slot is the checkout and process access for one workspace claim.
// Save and mutating helpers require the caller to hold the item's resource-operation
// lock. Exec checks the fence before starting, but does not hold a lock while
// the command runs: commands may themselves call wi.
type Slot interface {
	// Identity. Path is inside the slot and is suitable for command environments.
	// HostPath is for host consumers such as tmux and rendering. It may be empty.
	Path() string
	HostPath() string
	Kind() string
	Isolation() string

	// Files. These operations do not require a host-visible checkout.
	Put(context.Context, string, []byte, fs.FileMode) error
	List(context.Context) ([]string, bool, error)
	Read(context.Context, string) (workspacefiles.File, error)
	ReadDocument(context.Context, string) ([]byte, string, error)
	Save(context.Context, string, string, string) (workspacefiles.File, error)
	Search(context.Context, string) ([]string, error)
	AttachedCopyMatches(context.Context, string, int64, string) (bool, error)
	RemoveAttachedCopy(context.Context, string) error
	CopyRepositoryFiles(context.Context, string, map[string]bool, io.Writer) ([]string, error)

	// Status. Snapshot reads HEAD, branch and status together.
	Status(context.Context) (StatusResult, error)
	Snapshot(context.Context) (head, branch, status string, err error)

	// Commands. Checkout Git operations are helpers over Exec.
	Exec(context.Context, ExecRequest) (int, error)

	// Exchange with the repository store, including private snapshot objects.
	Export(context.Context, ...string) (ExportResult, error)
	Import(context.Context) (ImportResult, error)
	CaptureReviewSnapshot(context.Context, ...string) (contract.CheckoutSnapshot, error)

	// Lifecycle and checkout preparation.
	Ensure(context.Context) error
	SetupClaim(context.Context) (string, error)
	MarkSetup(context.Context) error
}

type SlotProvider interface {
	Slot(context.Context, model.Manifest) (Slot, error)
}

type TerminalSize = contract.TerminalSize
type ExecRequest = contract.ExecRequest

type SlotGit interface {
	Git
	ListFiles(context.Context, string) ([]string, error)
}

type Slots struct {
	registry  *placement.Registry
	git       Git
	resolve   Resolver
	snapshot  SnapshotGit
	copyFiles RepositoryFileCopier
	clone     CloneOptions
}

// WithClone supplies what clone slots need.
func (s *Slots) WithClone(o CloneOptions) *Slots { s.clone = o; return s }

func NewSlots(git SlotGit, resolve Resolver) *Slots {
	return &Slots{git: git, resolve: resolve}
}

func (s *Slots) WithPlacementRegistry(r *placement.Registry) *Slots { s.registry = r; return s }

// WithSnapshotGit supplies the host checkout snapshot adapter.
func (s *Slots) WithSnapshotGit(g SnapshotGit) *Slots { s.snapshot = g; return s }

type RepositoryFileCopier func(context.Context, string, string, string, map[string]bool, io.Writer) ([]string, error)

func (s *Slots) WithRepositoryFiles(copyFiles RepositoryFileCopier) *Slots {
	s.copyFiles = copyFiles
	return s
}

// Slot uses the caller's resolved manifest without reading other items.
// Mutations re-resolve this item before acting on the captured claim.
func (s *Slots) Slot(ctx context.Context, m model.Manifest) (Slot, error) {
	if m.Checkout.Claim == nil {
		return nil, fmt.Errorf("item has no workspace claim")
	}
	host := &hostSlot{slots: s, claim: *m.Checkout.Claim, manifest: m}
	if p := m.Checkout.Claim.Placement; p != nil && p.Driver != "host" {
		direct := &directSlot{host: host, registry: s.registry}
		if p.CheckoutMode == "clone" {
			return &cloneSlot{direct: direct, clone: s.clone}, nil
		}
		return direct, nil
	}
	return host, nil
}

type hostSlot struct {
	slots    *Slots
	claim    model.WorkspaceClaim
	manifest model.Manifest
}

func (s *hostSlot) Kind() string      { return "host" }
func (s *hostSlot) Isolation() string { return "none" }
func (s *hostSlot) Path() string      { return s.claim.Path }
func (s *hostSlot) HostPath() string  { return s.claim.Path }
func (s *hostSlot) current(ctx context.Context) (model.Manifest, error) {
	m, err := s.slots.resolve(ctx, contract.ResolveOptions{Selector: s.manifest.ID})
	if err != nil {
		return m, err
	}
	c := m.Checkout.Claim
	if c == nil || c.ID != s.claim.ID || c.Generation != s.claim.Generation {
		return m, apperr.Stalef("workspace claim changed since it was read; reload before continuing")
	}
	return m, nil
}
func (s *hostSlot) List(ctx context.Context) ([]string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	git, ok := s.slots.git.(SlotGit)
	if !ok {
		return nil, false, fmt.Errorf("Git adapter does not support file listing")
	}
	listed, err := git.ListFiles(ctx, s.Path())
	if err != nil {
		return nil, false, err
	}
	paths, truncated := workspacefiles.Paths(listed)
	return paths, truncated, nil
}
func (s *hostSlot) Read(ctx context.Context, path string) (workspacefiles.File, error) {
	return workspacefiles.Read(s.Path(), path)
}
func (s *hostSlot) ReadDocument(ctx context.Context, path string) ([]byte, string, error) {
	return workspacefiles.ReadDocument(s.Path(), path)
}
func (s *hostSlot) Save(ctx context.Context, path, content, digest string) (workspacefiles.File, error) {
	if _, err := s.current(ctx); err != nil {
		return workspacefiles.File{}, err
	}
	return workspacefiles.Save(s.Path(), path, content, digest)
}
func (s *hostSlot) Search(ctx context.Context, query string) ([]string, error) {
	git, ok := s.slots.git.(SlotGit)
	if !ok {
		return nil, fmt.Errorf("Git adapter does not support file listing")
	}
	return workspacefiles.Search(ctx, git.ListFiles, s.Path(), query)
}
func (s *hostSlot) Status(ctx context.Context) (StatusResult, error) {
	return inspectStatus(ctx, s.slots.git, s.manifest)
}
func (s *hostSlot) Exec(ctx context.Context, req ExecRequest) (int, error) {
	if _, err := s.current(ctx); err != nil {
		return 0, err
	}
	if len(req.Argv) == 0 {
		return 0, fmt.Errorf("exec requires argv")
	}
	if req.Directory != "" && !filepath.IsLocal(req.Directory) {
		return 0, fmt.Errorf("exec directory must be relative to the checkout")
	}
	if req.StopProcessGroup && (req.InheritProcessGroup || req.Terminal != nil) {
		return 0, fmt.Errorf("stopping the process group requires a dedicated non-terminal command")
	}
	if req.InheritProcessGroup && req.Terminal != nil {
		return 0, fmt.Errorf("cannot allocate a terminal while inheriting a process group")
	}
	var terminalInput io.ReadCloser
	if req.Terminal != nil && req.Stdin != nil {
		var ok bool
		terminalInput, ok = req.Stdin.(io.ReadCloser)
		if !ok {
			return 0, fmt.Errorf("terminal stdin must be closable so execution can stop its reader")
		}
	}
	cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
	if req.Argv0 != "" {
		cmd.Args[0] = req.Argv0
	}
	cmd.Dir = filepath.Join(s.Path(), req.Directory)
	cmd.Env = req.Environment
	cmd.Stdin, cmd.Stdout, cmd.Stderr = req.Stdin, req.Stdout, req.Stderr
	if req.Session {
		// The terminal is the child's stdin, descriptor 0.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	} else if req.InheritProcessGroup {
		cmd.Cancel = func() error { return cmd.Process.Kill() }
	} else {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	cmd.WaitDelay = 2 * time.Second
	if req.StopProcessGroup {
		cmd.WaitDelay = 100 * time.Millisecond
	}
	var err error
	if req.Terminal == nil {
		err = cmd.Run()
	} else {
		// A terminal has one merged output stream, written to Stdout.
		cmd.SysProcAttr = &syscall.SysProcAttr{}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
		terminal, startErr := pty.StartWithSize(cmd, &pty.Winsize{Rows: req.Terminal.Rows, Cols: req.Terminal.Columns})
		if startErr != nil {
			return 0, startErr
		}
		defer terminal.Close()
		if terminalInput != nil {
			inputDone := make(chan struct{})
			go func() {
				defer close(inputDone)
				_, _ = io.Copy(terminal, terminalInput)
			}()
			defer func() {
				_ = terminal.Close()
				_ = terminalInput.Close()
				<-inputDone
			}()
		}
		copied := make(chan struct{})
		go func() {
			defer close(copied)
			if req.Stdout != nil {
				_, _ = io.Copy(req.Stdout, terminal)
			} else {
				_, _ = io.Copy(io.Discard, terminal)
			}
		}()
		err = cmd.Wait()
		// Drain output before closing the master. A descendant can retain the
		// slave after its parent exits, so bound that wait as for non-terminal exec.
		timer := time.NewTimer(cmd.WaitDelay)
		select {
		case <-copied:
		case <-timer.C:
			_ = terminal.Close()
			<-copied
		}
		timer.Stop()
	}
	if req.StopProcessGroup && cmd.Process != nil && !req.InheritProcessGroup {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	var exit *exec.ExitError
	switch {
	case err == nil || (req.StopProcessGroup && errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success()):
		return 0, nil
	case errors.As(err, &exit):
		return exit.ExitCode(), nil
	case ctx.Err() != nil:
		return -1, nil
	default:
		return 0, err
	}
}
