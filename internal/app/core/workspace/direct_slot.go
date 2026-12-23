package workspace

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/model"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/placement"
	"github.com/regb/workitem/internal/workspacefiles"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// directSlot is a worktree-mode slot of a non-isolating host driver. It shares
// the host worktree, so its file, status, snapshot and setup-marker
// operations run in the daemon on the host path, which is the same path in
// the slot. Every process it starts goes through the pinned driver. It
// implements Slot explicitly, not by embedding the host slot, so each
// operation states where it runs: a clone or enclosed slot, which has no
// shared worktree, must not inherit host file access by accident.
type directSlot struct {
	host     *hostSlot
	registry *placement.Registry
}

var _ Slot = (*directSlot)(nil)

// Identity comes from the claim's pinned placement.
func (s *directSlot) Path() string      { return s.host.claim.Path }
func (s *directSlot) HostPath() string  { return s.host.claim.HostPath }
func (s *directSlot) Kind() string      { return s.host.claim.Placement.Kind }
func (s *directSlot) Isolation() string { return s.host.claim.Placement.Isolation }

// Files: in the daemon, on the shared worktree's host path.
func (s *directSlot) Put(ctx context.Context, path string, content []byte, mode fs.FileMode) error {
	return s.host.Put(ctx, path, content, mode)
}
func (s *directSlot) List(ctx context.Context) ([]string, bool, error) { return s.host.List(ctx) }
func (s *directSlot) Read(ctx context.Context, path string) (workspacefiles.File, error) {
	return s.host.Read(ctx, path)
}
func (s *directSlot) ReadDocument(ctx context.Context, path string) ([]byte, string, error) {
	return s.host.ReadDocument(ctx, path)
}
func (s *directSlot) Save(ctx context.Context, path, content, digest string) (workspacefiles.File, error) {
	return s.host.Save(ctx, path, content, digest)
}
func (s *directSlot) Search(ctx context.Context, query string) ([]string, error) {
	return s.host.Search(ctx, query)
}
func (s *directSlot) AttachedCopyMatches(ctx context.Context, path string, size int64, digest string) (bool, error) {
	return s.host.AttachedCopyMatches(ctx, path, size, digest)
}
func (s *directSlot) RemoveAttachedCopy(ctx context.Context, path string) error {
	return s.host.RemoveAttachedCopy(ctx, path)
}
func (s *directSlot) CopyRepositoryFiles(ctx context.Context, source string, skip map[string]bool, log io.Writer) ([]string, error) {
	return s.host.CopyRepositoryFiles(ctx, source, skip, log)
}

// Status and snapshots: Git in the daemon, on the shared worktree's host path.
func (s *directSlot) Status(ctx context.Context) (StatusResult, error) { return s.host.Status(ctx) }
func (s *directSlot) Snapshot(ctx context.Context) (string, string, string, error) {
	return s.host.Snapshot(ctx)
}
func (s *directSlot) CaptureReviewSnapshot(ctx context.Context, excluded ...string) (contract.CheckoutSnapshot, error) {
	return s.host.CaptureReviewSnapshot(ctx, excluded...)
}

// Exchange: a worktree shares the store's objects and refs; nothing moves.
func (s *directSlot) Export(ctx context.Context, excluded ...string) (ExportResult, error) {
	return s.host.Export(ctx, excluded...)
}
func (s *directSlot) Import(ctx context.Context) (ImportResult, error) { return s.host.Import(ctx) }

// Setup marker: in the worktree's Git directory, on the host.
func (s *directSlot) SetupClaim(ctx context.Context) (string, error) { return s.host.SetupClaim(ctx) }
func (s *directSlot) MarkSetup(ctx context.Context) error            { return s.host.MarkSetup(ctx) }

// gitExecutable names Git for GitOperations, which runs it through Exec.
func (s *directSlot) gitExecutable() string { return s.host.gitExecutable() }

func (s *directSlot) backend() (*placement.Backend, error) {
	p := s.host.claim.Placement
	if s.registry == nil || p == nil {
		return nil, fmt.Errorf("slot driver registry is not configured")
	}
	host := p.Kind == "host" && p.Isolation == "none" && (p.CheckoutMode == "worktree" || p.CheckoutMode == "clone")
	// A process sandbox runs on this host too, around its own clone.
	sandboxed := p.Kind == sandboxKind && (p.Isolation == "none" || p.Isolation == "process") && p.CheckoutMode == "clone"
	// A container or VM holds its own clone, reached through the driver's
	// exec and, for agents, a slot agent.
	relayed := p.Relayed() && p.CheckoutMode == "clone"
	if !host && !sandboxed && !relayed {
		return nil, fmt.Errorf("unsupported direct placement")
	}
	return s.registry.Driver(p.Driver, p.Config, p.DriverCommand, p.DriverPath)
}

// Ensure checks the shared worktree on the host, then the driver's slot.
func (s *directSlot) Ensure(ctx context.Context) error {
	if err := s.host.Ensure(ctx); err != nil {
		return err
	}
	return s.ensureDriver(ctx)
}

// ensureDriver checks the driver's slot, starting a stopped one.
func (s *directSlot) ensureDriver(ctx context.Context) error {
	b, err := s.backend()
	if err != nil {
		return err
	}
	p := s.host.claim.Placement
	if p.State != "ready" || len(p.Handle) == 0 {
		return fmt.Errorf("slot placement is not ready")
	}
	status, err := b.Status(ctx, p.Handle)
	if err != nil {
		return err
	}
	switch status.State {
	case slotprotocol.StateRunning:
		return nil
	case slotprotocol.StateStopped:
		return b.Start(ctx, p.Handle)
	case slotprotocol.StateMissing:
		return s.missing(ctx, b, status)
	default:
		return fmt.Errorf("invalid slot state %q", status.State)
	}
}

func (s *directSlot) missing(ctx context.Context, b *placement.Backend, status slotprotocol.Status) *SlotMissingError {
	missing := &SlotMissingError{SlotID: s.host.claim.Placement.SlotID, Reason: status.Message}
	if description, err := b.Describe(ctx); err == nil {
		missing.Ephemeral = !description.Capabilities.Persistent
	}
	return missing
}

// SlotState asks the driver for the slot's state.
func (s *directSlot) SlotState(ctx context.Context) (slotprotocol.Status, error) {
	b, err := s.backend()
	if err != nil {
		return slotprotocol.Status{}, err
	}
	return b.Status(ctx, s.host.claim.Placement.Handle)
}

// Exec runs the process through the pinned driver. Only the variables the
// request names cross into the slot: an absent environment is empty, never
// the daemon's.
func (s *directSlot) Exec(ctx context.Context, req ExecRequest) (int, error) {
	if req.Directory != "" && !filepath.IsLocal(req.Directory) {
		return 0, fmt.Errorf("exec directory must be relative to the checkout")
	}
	return s.execAt(ctx, filepath.Join(s.Path(), req.Directory), req)
}

// execAt runs the process in dir, a directory of the slot: the checkout or,
// for a clone's seed, the slot's root.
func (s *directSlot) execAt(ctx context.Context, dir string, req ExecRequest) (int, error) {
	if !req.Joins {
		if _, err := s.host.current(ctx); err != nil {
			return 0, err
		}
	}
	if len(req.Argv) == 0 {
		return 0, fmt.Errorf("exec requires argv")
	}
	if req.StopProcessGroup && (req.InheritProcessGroup || req.Terminal != nil) {
		return 0, fmt.Errorf("stopping the process group requires a dedicated non-terminal command")
	}
	b, err := s.backend()
	if err != nil {
		return 0, err
	}
	p := s.host.claim.Placement
	if p.State != "ready" || len(p.Handle) == 0 {
		return 0, fmt.Errorf("slot placement is not ready")
	}
	if req.Terminal != nil {
		return 0, fmt.Errorf("terminal allocation is not supported by this direct slot implementation")
	}
	env := map[string]string{}
	for _, entry := range req.Environment {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			env[key] = value
		}
	}
	request := slotprotocol.ExecRequest{Argv: req.Argv, Argv0: req.Argv0, Env: env, Dir: dir, StopProcessGroup: req.StopProcessGroup}
	if Enclosing(s.host.claim) {
		request.Env = EnclosedEnvironment(p.PassEnvironment, req)
		request.Grants = append(enclosedExecutables(s.gitExecutable()), req.Grants...)
		// The process keeps the caller's terminal: a TUI agent, a shell.
		request.TTY = req.InheritProcessGroup
		request.Terminals = req.Terminals
	}
	code, err := b.Exec(ctx, p.Handle, request, slotprotocol.Stdio{Stdin: req.Stdin, Stdout: req.Stdout, Stderr: req.Stderr})
	// The driver could not start the process: a full or read-only
	// filesystem in the slot is named as such.
	return code, slotStorageError(p.SlotID, err)
}

// sandboxKind is the slot kind of the process sandbox drivers.
const sandboxKind = model.SandboxKind

// Enclosing reports a claim whose slot encloses its processes.
func Enclosing(c model.WorkspaceClaim) bool { return c.Enclosed() }

// EnclosedEnvironment is what crosses into an enclosing slot of an exec's
// environment: wi's own WI_* variables, the variables the caller names as
// explicit, the profile's passed variables (from the request, else from
// this process's environment), and TERM and COLORTERM. Nothing else the
// caller inherited from the daemon crosses.
func EnclosedEnvironment(pass []string, req ExecRequest) map[string]string {
	given := map[string]string{}
	for _, entry := range req.Environment {
		if key, value, ok := strings.Cut(entry, "="); ok {
			given[key] = value
		}
	}
	keep := map[string]bool{"TERM": true, "COLORTERM": true}
	for _, name := range req.Explicit {
		keep[name] = true
	}
	out := map[string]string{}
	for key, value := range given {
		if strings.HasPrefix(key, "WI_") || keep[key] {
			out[key] = value
		}
	}
	for _, name := range pass {
		if value, ok := given[name]; ok {
			out[name] = value
		} else if value, ok := os.LookupEnv(name); ok {
			out[name] = value
		}
	}
	return out
}

// enclosedExecutables are what wi itself runs in an enclosing slot: its own
// executable (the file helper, agent drivers, the agent's wi) and Git.
func enclosedExecutables(git string) []slotprotocol.Grant {
	grants := []slotprotocol.Grant{}
	if self, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(self); err == nil {
			grants = append(grants, slotprotocol.Grant{Path: resolved, Access: slotprotocol.GrantExecute})
		}
	}
	if filepath.IsAbs(git) {
		grants = append(grants, slotprotocol.Grant{Path: filepath.Clean(git), Access: slotprotocol.GrantExecute})
	}
	return grants
}
