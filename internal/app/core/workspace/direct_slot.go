package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/placement"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// directSlot shares host files and sockets, but starts every requested process
// through the pinned external driver. Only non-isolating host drivers are
// supported until clone and enclosing implementations exist.
type directSlot struct {
	*hostSlot
	registry *placement.Registry
}

func (s *directSlot) backend() (*placement.Backend, error) {
	p := s.claim.Placement
	if s.registry == nil || p == nil {
		return nil, fmt.Errorf("slot driver registry is not configured")
	}
	if p.Kind != "host" || p.Isolation != "none" || p.CheckoutMode != "worktree" {
		return nil, fmt.Errorf("unsupported direct placement")
	}
	return s.registry.Driver(p.Driver, p.Config, p.DriverCommand, p.DriverPath)
}
func (s *directSlot) Ensure(ctx context.Context) error {
	if err := s.hostSlot.Ensure(ctx); err != nil {
		return err
	}
	b, err := s.backend()
	if err != nil {
		return err
	}
	p := s.claim.Placement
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
		return fmt.Errorf("claimed slot %s is missing; retry or release the claim", p.SlotID)
	default:
		return fmt.Errorf("invalid slot state %q", status.State)
	}
}
func (s *directSlot) Exec(ctx context.Context, req ExecRequest) (int, error) {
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
	b, err := s.backend()
	if err != nil {
		return 0, err
	}
	p := s.claim.Placement
	if p.State != "ready" || len(p.Handle) == 0 {
		return 0, fmt.Errorf("slot placement is not ready")
	}
	if req.Terminal != nil {
		return 0, fmt.Errorf("terminal allocation is not supported by this direct slot implementation")
	}
	env := map[string]string{}
	entries := req.Environment
	if entries == nil {
		entries = os.Environ()
	}
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			env[key] = value
		}
	}
	return b.Exec(ctx, p.Handle, slotprotocol.ExecRequest{Argv: req.Argv, Argv0: req.Argv0, Env: env, Dir: filepath.Join(s.Path(), req.Directory), StopProcessGroup: req.StopProcessGroup}, slotprotocol.Stdio{Stdin: req.Stdin, Stdout: req.Stdout, Stderr: req.Stderr})
}
