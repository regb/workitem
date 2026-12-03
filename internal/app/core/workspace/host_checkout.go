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

func (s *Service) slot(m model.Manifest) *hostSlot {
	return &hostSlot{slots: &Slots{git: s.git, resolve: s.resolve}, claim: *m.Checkout.Claim, manifest: m}
}

// Worktrees share the store's objects and refs. There is nothing to transfer.
func (s *hostSlot) Export(ctx context.Context) error { _, err := s.current(ctx); return err }
func (s *hostSlot) Import(ctx context.Context) error { _, err := s.current(ctx); return err }
func (s *hostSlot) CurrentBranch(ctx context.Context) (string, error) {
	return s.slots.git.CurrentBranch(ctx, s.Path())
}
func (s *hostSlot) Head(ctx context.Context) (string, error) { return s.slots.git.Head(ctx, s.Path()) }
func (s *hostSlot) StatusPorcelain(ctx context.Context) (string, error) {
	return s.slots.git.StatusPorcelain(ctx, s.Path())
}

type checkoutGit interface {
	StatusPaths(context.Context, string) ([]string, error)
	UpdateIndexRefresh(context.Context, string) error
	ReadTreeMergeUpdate(context.Context, string, string, string) error
	EnsureClean(context.Context, string) error
	EnsureNoOperationInProgress(context.Context, string, string) error
	EnsureNoUnmerged(context.Context, string) error
	RebaseOnto(context.Context, string, string) error
	IgnoredPaths(context.Context, string) ([]string, error)
	UntrackedFiles(context.Context, string) ([]string, error)
	ReviewFiles(context.Context, string, string, string, bool) ([]gitpkg.ReviewPath, bool, error)
}

func (s *hostSlot) checkoutGit() (checkoutGit, error) {
	g, ok := s.slots.git.(checkoutGit)
	if !ok {
		return nil, fmt.Errorf("Git adapter does not support checkout operations")
	}
	return g, nil
}
func (s *hostSlot) StatusPaths(ctx context.Context) ([]string, error) {
	g, err := s.checkoutGit()
	if err != nil {
		return nil, err
	}
	return g.StatusPaths(ctx, s.Path())
}
func (s *hostSlot) UpdateIndexRefresh(ctx context.Context) error {
	if _, err := s.current(ctx); err != nil {
		return err
	}
	g, err := s.checkoutGit()
	if err != nil {
		return err
	}
	return g.UpdateIndexRefresh(ctx, s.Path())
}
func (s *hostSlot) ReadTreeMergeUpdate(ctx context.Context, oldSHA, newSHA string) error {
	if _, err := s.current(ctx); err != nil {
		return err
	}
	g, err := s.checkoutGit()
	if err != nil {
		return err
	}
	return g.ReadTreeMergeUpdate(ctx, s.Path(), oldSHA, newSHA)
}
func (s *hostSlot) EnsureClean(ctx context.Context) error {
	g, err := s.checkoutGit()
	if err != nil {
		return err
	}
	return g.EnsureClean(ctx, s.Path())
}
func (s *hostSlot) EnsureNoOperationInProgress(ctx context.Context, operation string) error {
	g, err := s.checkoutGit()
	if err != nil {
		return err
	}
	return g.EnsureNoOperationInProgress(ctx, s.Path(), operation)
}
func (s *hostSlot) EnsureNoUnmerged(ctx context.Context) error {
	g, err := s.checkoutGit()
	if err != nil {
		return err
	}
	return g.EnsureNoUnmerged(ctx, s.Path())
}
func (s *hostSlot) Rebase(ctx context.Context, target string) error {
	if _, err := s.current(ctx); err != nil {
		return err
	}
	g, err := s.checkoutGit()
	if err != nil {
		return err
	}
	return g.RebaseOnto(ctx, s.Path(), target)
}
func (s *hostSlot) IgnoredPaths(ctx context.Context) ([]string, error) {
	g, err := s.checkoutGit()
	if err != nil {
		return nil, err
	}
	return g.IgnoredPaths(ctx, s.Path())
}
func (s *hostSlot) UntrackedFiles(ctx context.Context) ([]string, error) {
	g, ok := s.slots.git.(interface {
		UntrackedFiles(context.Context, string) ([]string, error)
	})
	if !ok {
		return nil, fmt.Errorf("Git adapter does not support untracked files")
	}
	return g.UntrackedFiles(ctx, s.Path())
}
func (s *hostSlot) ReviewFiles(ctx context.Context, base, head string) ([]contract.ReviewPath, bool, error) {
	g, err := s.checkoutGit()
	if err != nil {
		return nil, false, err
	}
	paths, truncated, err := g.ReviewFiles(ctx, s.Path(), base, head, true)
	result := make([]contract.ReviewPath, len(paths))
	for i, path := range paths {
		result[i] = contract.ReviewPath{Path: path.Path, Change: path.Change}
	}
	return result, truncated, err
}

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

func (s *hostSlot) ReviewResolve(ctx context.Context, ref string) (string, error) {
	g, ok := s.slots.git.(interface {
		ReviewResolve(context.Context, string, string) (string, error)
	})
	if !ok {
		return "", fmt.Errorf("Git adapter does not support review resolution")
	}
	return g.ReviewResolve(ctx, s.Path(), ref)
}
