package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/app/contract"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/workspacefiles"
)

func (s *hostSlot) Ensure(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(s.Path())
	if err == nil && !info.IsDir() {
		return fmt.Errorf("checkout is not a directory")
	}
	return err
}

func (s *Service) slot(m model.Manifest) Slot {
	host := &hostSlot{slots: &Slots{git: s.git, resolve: s.resolve, registry: s.registry}, claim: *m.Checkout.Claim, manifest: m}
	if p := m.Checkout.Claim.Placement; p != nil && p.Driver != "host" {
		return &directSlot{hostSlot: host, registry: s.registry}
	}
	return host
}

// Worktrees share the store's objects and refs. There is nothing to transfer.
func (s *hostSlot) Export(ctx context.Context) error { _, err := s.current(ctx); return err }
func (s *hostSlot) Import(ctx context.Context) error { _, err := s.current(ctx); return err }

type SnapshotGit interface {
	ValidateReviewCheckout(context.Context, string, string) error
	ReviewResolve(context.Context, string, string) (string, error)
	CurrentBranch(context.Context, string) (string, error)
	CaptureReviewSnapshotExcluding(context.Context, string, string, string, []string) (gitpkg.ReviewSnapshot, error)
}

func (s *hostSlot) CaptureReviewSnapshot(ctx context.Context, excluded ...string) (contract.CheckoutSnapshot, error) {
	if err := s.Export(ctx); err != nil {
		return contract.CheckoutSnapshot{}, err
	}
	g := s.slots.snapshot
	if g == nil {
		return contract.CheckoutSnapshot{}, fmt.Errorf("snapshot adapter is not configured")
	}
	root := s.manifest.Repository.OperationalRoot()
	if err := g.ValidateReviewCheckout(ctx, root, s.Path()); err != nil {
		return contract.CheckoutSnapshot{}, err
	}
	head, err := g.ReviewResolve(ctx, s.Path(), "HEAD")
	if err != nil {
		return contract.CheckoutSnapshot{}, err
	}
	branch, err := g.CurrentBranch(ctx, s.Path())
	if err != nil {
		return contract.CheckoutSnapshot{}, err
	}
	snapshot, err := g.CaptureReviewSnapshotExcluding(ctx, s.Path(), head, branch, excluded)
	result := contract.CheckoutSnapshot{
		Commit: snapshot.Commit, Tree: snapshot.Tree, Head: snapshot.Head,
		Detached: snapshot.Detached, Branch: snapshot.Branch,
	}
	for _, e := range snapshot.Excluded {
		result.Excluded = append(result.Excluded, contract.SnapshotExclusion{Path: e.Path, Reason: e.Reason})
	}
	if err != nil {
		return result, err
	}
	return result, g.ValidateReviewCheckout(ctx, root, s.Path())
}
func (s *hostSlot) AttachedCopyMatches(ctx context.Context, path string, size int64, digestHex string) (bool, error) {
	if err := workspacefiles.ValidPath(path); err != nil {
		return false, err
	}
	full := filepath.Join(s.Path(), filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return false, nil
	}
	content, err := os.ReadFile(full)
	if err != nil {
		return false, err
	}
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:]) == digestHex, nil
}
func (s *hostSlot) RemoveAttachedCopy(ctx context.Context, path string) error {
	if _, err := s.current(ctx); err != nil {
		return err
	}
	if err := workspacefiles.ValidPath(path); err != nil {
		return err
	}
	full := filepath.Join(s.Path(), filepath.FromSlash(path))
	if err := os.Remove(full); err != nil {
		return err
	}
	root := filepath.Clean(s.Path())
	for dir := filepath.Dir(full); dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break
		}
	}
	return nil
}

const setupMarker = "wi-setup-claim"

func (s *hostSlot) setupGitDir() (string, error) {
	content, err := os.ReadFile(filepath.Join(s.Path(), ".git"))
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(content)), "gitdir: ")
	if !ok {
		return "", errors.New("not a linked worktree")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(s.Path(), dir)
	}
	return dir, nil
}
func (s *hostSlot) SetupClaim(ctx context.Context) (string, error) {
	dir, err := s.setupGitDir()
	if err != nil {
		return "", err
	}
	content, err := os.ReadFile(filepath.Join(dir, setupMarker))
	return strings.TrimSpace(string(content)), err
}
func (s *hostSlot) MarkSetup(ctx context.Context) error {
	if _, err := s.current(ctx); err != nil {
		return err
	}
	dir, err := s.setupGitDir()
	if err != nil {
		return err
	}
	staged, err := os.CreateTemp(dir, ".wi-staged-*")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	if _, err := staged.Write([]byte(s.claim.ID)); err != nil {
		staged.Close()
		return err
	}
	if err := staged.Close(); err != nil {
		return err
	}
	return os.Rename(staged.Name(), filepath.Join(dir, setupMarker))
}

func (s *hostSlot) CopyRepositoryFiles(ctx context.Context, source string, skip map[string]bool, log io.Writer) ([]string, error) {
	if _, err := s.current(ctx); err != nil {
		return nil, err
	}
	if s.slots.copyFiles == nil {
		return nil, fmt.Errorf("repository file adapter is not configured")
	}
	return s.slots.copyFiles(ctx, s.Path(), source, s.claim.ID, skip, log)
}

func (s *hostSlot) Snapshot(ctx context.Context) (head, branch, status string, err error) {
	if combined, ok := s.slots.git.(interface {
		WorktreeSnapshot(context.Context, string) (string, string, string, error)
	}); ok {
		return combined.WorktreeSnapshot(ctx, s.Path())
	}
	var branchErr, headErr, statusErr error
	branch, branchErr = s.slots.git.CurrentBranch(ctx, s.Path())
	head, headErr = s.slots.git.Head(ctx, s.Path())
	status, statusErr = s.slots.git.StatusPorcelain(ctx, s.Path())
	return head, branch, status, errors.Join(branchErr, headErr, statusErr)
}
