package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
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
// Save and CommitAll require the caller to hold the item's resource-operation
// lock. Exec checks the fence before starting, but does not hold a lock while
// the command runs: commands may themselves call wi.
type Slot interface {
	Path() string
	HostPath() string
	List(context.Context) ([]string, bool, error)
	Read(context.Context, string) (workspacefiles.File, error)
	ReadDocument(context.Context, string) ([]byte, string, error)
	Save(context.Context, string, string, string) (workspacefiles.File, error)
	Search(context.Context, string) ([]string, error)
	Status(context.Context) (StatusResult, error)
	CommitAll(context.Context, string) (string, error)
	Exec(context.Context, ExecRequest) (int, error)
}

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

type SlotGit interface {
	Git
	ListFiles(context.Context, string) ([]string, error)
}

type Slots struct {
	store   Store
	git     SlotGit
	resolve Resolver
}

func NewSlots(store Store, git SlotGit, resolve Resolver) *Slots {
	return &Slots{store: store, git: git, resolve: resolve}
}

func (s *Slots) Slot(ctx context.Context, claim model.WorkspaceClaim) (Slot, error) {
	manifests, errs := s.store.ListManifests()
	for _, m := range manifests {
		if m.Checkout.Claim != nil && m.Checkout.Claim.ID == claim.ID {
			// Paths come from durable state, never from the supplied fence.
			claim.Path = m.Checkout.Claim.Path
			return &hostSlot{slots: s, claim: claim, manifest: m}, nil
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return nil, apperr.Stalef("workspace claim changed since it was read; reload before continuing")
}

type hostSlot struct {
	slots    *Slots
	claim    model.WorkspaceClaim
	manifest model.Manifest
}

func (s *hostSlot) Path() string     { return s.claim.Path }
func (s *hostSlot) HostPath() string { return s.claim.Path }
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
	listed, err := s.slots.git.ListFiles(ctx, s.Path())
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
	return workspacefiles.Search(ctx, s.slots.git.ListFiles, s.Path(), query)
}
func (s *hostSlot) Status(ctx context.Context) (StatusResult, error) {
	return inspectStatus(ctx, s.slots.git, s.manifest)
}
func (s *hostSlot) CommitAll(ctx context.Context, message string) (string, error) {
	if _, err := s.current(ctx); err != nil {
		return "", err
	}
	return s.slots.git.CommitAll(ctx, s.Path(), message)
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
	cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
	cmd.Dir = filepath.Join(s.Path(), req.Directory)
	cmd.Env = req.Environment
	cmd.Stdin, cmd.Stdout, cmd.Stderr = req.Stdin, req.Stdout, req.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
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
		if req.Stdin != nil {
			go func() { _, _ = io.Copy(terminal, req.Stdin) }()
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
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit):
		return exit.ExitCode(), nil
	case ctx.Err() != nil:
		return -1, nil
	default:
		return 0, err
	}
}
