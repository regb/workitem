package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/regb/workitem/internal/app/contract"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
)

// hostPool owns allocation, preparation and reuse of local worktrees.
type hostPool struct {
	store   Store
	git     Git
	prepare PrepareCheckout
	keep    func(context.Context, model.Manifest) ([]string, error)
	// refs runs Git on the repository's store, for the refs that keep a
	// released checkout's commits.
	refs gitpkg.Client
}

func (s *Service) hostPool() *hostPool {
	return &hostPool{store: s.store, git: s.git, prepare: s.prepare, keep: s.keep, refs: s.cloneGit()}
}

// BranchMismatch says that a checkout is not on its item's branch, and how
// to put it back: current is "" for a detached HEAD.
func BranchMismatch(expected, current string) error {
	return fmt.Errorf("checkout is on %s, not the item's branch %s; run `git checkout %s` in the checkout", checkedOut(current), expected, expected)
}

// checkedOut names what a checkout is on: a branch, or a detached HEAD.
func checkedOut(branch string) string {
	if branch == "" {
		return "a detached HEAD"
	}
	return "branch " + branch
}

// UncommittedElsewhere refuses to commit changes in a checkout that is not
// on its item's branch: wi commits only to the item's branch.
func UncommittedElsewhere(expected, current string) error {
	return fmt.Errorf("checkout has uncommitted changes on %s, not the item's branch %s; commit or stash them there, or run `git checkout %s` to carry them to the item's branch, then retry", checkedOut(current), expected, expected)
}

// ensureCheckoutBranch checks that the checkout is on the item's branch:
// what reads or writes the item's branch through it (a merge's capture, a
// commit of its changes) needs it there. Releasing it does not.
func (s *Service) ensureCheckoutBranch(ctx context.Context, m model.Manifest) error {
	if IsClone(m) {
		if SlotDestroying(m) {
			return nil
		}
		branch, err := GitOperations(s.slot(m)).CurrentBranch(ctx)
		if err != nil {
			return fmt.Errorf("could not inspect checkout branch: %w", err)
		}
		if expected := expectedCheckoutBranch(m); expected != "" && branch != expected {
			return BranchMismatch(expected, branch)
		}
		return nil
	}
	return s.hostPool().ensureCheckoutBranch(ctx, m)
}

type slotAssignment struct {
	Manifest model.Manifest
	Source   string
	Warnings []string
}

// reuseWarning reports what claiming a warm slot removed, if anything.
func reuseWarning(m model.Manifest, slot string) []string {
	if c := m.Checkout.Claim; c != nil {
		if summary := c.Reuse.Summary(slot); summary != "" {
			return []string{summary}
		}
	}
	return nil
}

type CheckoutRelease struct {
	Manifest model.Manifest
	LastHead string
	Dirty    bool
	Slot     bool
	// Destroyed: the slot was destroyed rather than kept warm.
	Destroyed bool
	Warnings  []string
}

func (s *hostPool) assignSlot(ctx context.Context, m model.Manifest) (slotAssignment, error) {
	branch := strings.TrimSpace(m.Checkout.Specification.Branch)
	if branch == "" {
		return slotAssignment{}, fmt.Errorf("cannot assign checkout: implementation branch is missing")
	}
	startPoint := strings.TrimSpace(m.Repository.CreatedFromCommit)
	if startPoint == "" {
		return slotAssignment{}, fmt.Errorf("cannot assign checkout: no last observed HEAD or created-from commit recorded")
	}
	repoKey := repositoryKey(m.Repository)
	slotsRoot := filepath.Join(s.store.WorktreesDir(), repoKey)
	if err := os.MkdirAll(slotsRoot, 0o700); err != nil {
		return slotAssignment{}, fmt.Errorf("create slots directory: %w", err)
	}
	assigned, err := s.assignedCheckoutPaths(m.ID)
	if err != nil {
		return slotAssignment{}, err
	}
	slots, maxIndex, err := listSlots(slotsRoot)
	if err != nil {
		return slotAssignment{}, err
	}
	warnings := []string{}
	var keep []string
	keepRead := false
	// An item that asked for a fresh slot never takes a warm one.
	if m.Checkout.Specification.FreshSlot {
		slots = nil
	}
	for _, slot := range slots {
		if assigned[slot.Path] {
			continue
		}
		// A worktree that cannot be written (its filesystem full or
		// read-only) would fail the claim later, less clearly: it is
		// destroyed, and the claim takes another or a new one.
		if err := probeSlot(slot.Path); err != nil {
			warnings = append(warnings, s.dropUnwritable(ctx, m.Repository.OperationalRoot(), slot.Path, err))
			continue
		}
		status, err := s.git.StatusPorcelain(ctx, slot.Path)
		if err != nil {
			warnings = append(warnings, "slot "+filepath.Base(slot.Path)+" is unavailable: "+err.Error())
			continue
		}
		// Changes to tracked files are someone's work: the slot is left
		// alone. Untracked files are what cleaning removes.
		if trackedChanges(status) {
			warnings = append(warnings, "slot "+filepath.Base(slot.Path)+" is dirty; skipped")
			continue
		}
		// A warm slot serves the item only once cleaned: nothing untracked
		// left but the paths the repository keeps, then on the item's
		// branch. Cleaning comes first, on the slot's own HEAD, so that a
		// file the previous item left where the new branch tracks one does
		// not stop the switch.
		if !keepRead {
			if keep, err = s.keep(ctx, m); err != nil {
				return slotAssignment{}, err
			}
			keepRead = true
		}
		removed, err := s.git.CleanCheckout(ctx, slot.Path, keep)
		if err != nil {
			warnings = append(warnings, "slot "+filepath.Base(slot.Path)+" could not be cleaned: "+err.Error())
			continue
		}
		source, err := s.switchExistingSlot(ctx, m, slot.Path, branch, startPoint)
		if err != nil {
			warnings = append(warnings, "slot "+filepath.Base(slot.Path)+" could not be assigned: "+err.Error())
			continue
		}
		reuse := model.NewSlotReuse(removed, keep)
		assigned, err := s.finishSlotAssignment(ctx, m, slot.Path, branch, source, warnings, true)
		if err == nil {
			assigned.Manifest.Checkout.Claim.Reuse = reuse
			assigned.Warnings = append(assigned.Warnings, reuseWarning(assigned.Manifest, filepath.Base(slot.Path))...)
		}
		return assigned, err
	}

	path := filepath.Join(slotsRoot, fmt.Sprintf("slot-%04d", maxIndex+1))
	source, err := s.createSlot(ctx, m, path, branch, startPoint)
	if err != nil {
		return slotAssignment{}, err
	}
	return s.finishSlotAssignment(ctx, m, path, branch, source, warnings, false)
}

// probeSlot checks a warm worktree before a claim takes it; tests replace it.
var probeSlot = probeWritable

// probeWritable checks that wi can write in a warm worktree: a directory
// of a new random name is made and removed in it, and in its Git
// administrative directory when that is a directory of its own. mkdir
// follows no link the previous item may have left.
func probeWritable(path string) error {
	dirs := []string{path}
	if gitdir, err := worktreeGitDir(path); err == nil && gitdir != "" {
		dirs = append(dirs, gitdir)
	}
	for _, dir := range dirs {
		probe, err := os.MkdirTemp(dir, ".wi-probe-")
		if err != nil {
			return err
		}
		if err := os.Remove(probe); err != nil {
			return err
		}
	}
	return nil
}

// worktreeGitDir reads the administrative directory a worktree's .git file
// names, if it names one that exists.
func worktreeGitDir(path string) (string, error) {
	content, err := os.ReadFile(filepath.Join(path, ".git"))
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(content)), "gitdir: ")
	if !ok {
		return "", nil
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(path, dir)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", err
	}
	return dir, nil
}

// dropUnwritable destroys a warm worktree wi cannot write in, and says so.
func (s *hostPool) dropUnwritable(ctx context.Context, repoRoot, path string, cause error) string {
	reason := "could not be written"
	switch full, readOnly := storageFailure(cause); {
	case readOnly:
		reason = "had a read-only filesystem"
	case full:
		reason = "had a full filesystem"
	}
	// Changes to tracked files are someone's work: such a slot is left.
	if status, err := s.git.StatusPorcelain(ctx, path); err != nil || trackedChanges(status) {
		return fmt.Sprintf("warm slot %s %s (%v); it may hold changes, so it is left; skipped", filepath.Base(path), reason, cause)
	}
	if err := removeWorktreeSlot(ctx, s.git, repoRoot, path); err != nil {
		return fmt.Sprintf("warm slot %s %s (%v); could not destroy it (%v); skipped", filepath.Base(path), reason, cause, err)
	}
	return fmt.Sprintf("warm slot %s %s (%v); destroyed it", filepath.Base(path), reason, cause)
}

// trackedChanges reports porcelain status lines other than untracked files.
func trackedChanges(status string) bool {
	for _, line := range strings.Split(status, "\n") {
		if line = strings.TrimRight(line, "\r"); strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "?? ") {
			return true
		}
	}
	return false
}

func (s *hostPool) finishSlotAssignment(ctx context.Context, m model.Manifest, path, branch, source string, warnings []string, reused bool) (slotAssignment, error) {
	if m.Checkout.Claim != nil || m.Checkout.ClaimGeneration == ^uint64(0) {
		return slotAssignment{}, fmt.Errorf("cannot prepare an occupied or exhausted checkout claim")
	}
	if s.prepare != nil {
		w, err := s.prepare(ctx, contract.CheckoutPreparation{ItemID: m.ID, RepositoryID: m.Repository.ID, Path: path, Generation: m.Checkout.ClaimGeneration + 1, Reused: reused})
		warnings = append(warnings, w...)
		if err != nil {
			return slotAssignment{}, fmt.Errorf("prepare checkout before claim publication: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return slotAssignment{}, err
	}
	if _, err := m.Checkout.AssignNewClaim(m.Checkout.Specification.Executor, repositoryKey(m.Repository), filepath.Base(path), path); err != nil {
		return slotAssignment{}, err
	}
	return slotAssignment{Manifest: m, Source: source, Warnings: warnings}, nil
}

func (s *hostPool) switchExistingSlot(ctx context.Context, m model.Manifest, path, branch, startPoint string) (string, error) {
	exists, err := s.git.BranchExists(ctx, m.Repository.OperationalRoot(), branch)
	if err != nil {
		return "", err
	}
	if exists {
		if err := s.git.Switch(ctx, path, branch, "", false); err != nil {
			return "", err
		}
		return filepath.Base(path) + " branch " + branch, nil
	}
	if err := s.git.Switch(ctx, path, branch, startPoint, true); err != nil {
		return "", err
	}
	return filepath.Base(path) + " new branch " + branch + " from " + startPoint, nil
}

func (s *hostPool) createSlot(ctx context.Context, m model.Manifest, path, branch, startPoint string) (string, error) {
	exists, err := s.git.BranchExists(ctx, m.Repository.OperationalRoot(), branch)
	if err != nil {
		return "", err
	}
	if exists {
		if err := s.git.WorktreeAdd(ctx, model.WorktreeAddOptions{RepoRoot: m.Repository.OperationalRoot(), Path: path, Branch: branch}); err != nil {
			return "", fmt.Errorf("create slot from branch: %w", err)
		}
		return filepath.Base(path) + " branch " + branch, nil
	}
	if err := s.git.WorktreeAdd(ctx, model.WorktreeAddOptions{RepoRoot: m.Repository.OperationalRoot(), Path: path, Branch: branch, StartPoint: startPoint, NewBranch: true}); err != nil {
		return "", fmt.Errorf("create slot from %s: %w", startPoint, err)
	}
	return filepath.Base(path) + " new branch " + branch + " from " + startPoint, nil
}

// repositorySlots serializes slot assignment per repository, across the
// daemon: the workspace service is built per call, so the locks are shared.
// allRepositorySlots is held shared by every repository lock, so taking it
// exclusively stops assignment in every repository at once.
var (
	repositorySlots    sync.Map
	allRepositorySlots sync.RWMutex
)

// lockRepositorySlots takes a repository's slot-assignment lock and returns
// its release. It is not reentrant.
func lockRepositorySlots(key string) func() {
	allRepositorySlots.RLock()
	value, _ := repositorySlots.LoadOrStore(key, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return func() {
		lock.Unlock()
		allRepositorySlots.RUnlock()
	}
}

// LockSlotAssignment holds back claims from choosing and reserving slots in
// one repository, by its repository key, or in every repository when the key
// is empty. A claim saves its slot reservation under this lock, so a caller
// holding it reads every reservation made so far and none can appear until
// it releases the lock.
func LockSlotAssignment(repositoryKey string) func() {
	if repositoryKey == "" {
		allRepositorySlots.Lock()
		return allRepositorySlots.Unlock
	}
	return lockRepositorySlots(repositoryKey)
}

// collecting names the slots collection is destroying. Collection marks a
// slot under its repository's slot-assignment lock, after reading the claims
// again, then destroys it outside the lock; a claim reserving that slot ID
// meanwhile is refused and retried, rather than given a slot being destroyed.
var collecting sync.Map

// BeginCollect marks slotID as being collected and returns its release. The
// caller holds the slot's repository's slot-assignment lock.
func BeginCollect(slotID string) func() {
	collecting.Store(slotID, struct{}{})
	return func() { collecting.Delete(slotID) }
}

// refuseCollecting refuses reserving a slot collection is destroying. The
// caller holds the repository's slot-assignment lock.
func refuseCollecting(p *model.Placement) error {
	if p == nil || p.SlotID == "" {
		return nil
	}
	if _, ok := collecting.Load(p.SlotID); ok {
		return fmt.Errorf("slot %s is being collected; retry", p.SlotID)
	}
	return nil
}

func (s *hostPool) assignedCheckoutPaths(excludeID string) (map[string]bool, error) {
	items, errs := s.store.ListManifests()
	if len(errs) > 0 {
		return nil, errs[0]
	}
	assigned := map[string]bool{}
	for _, item := range items {
		if item.ID == excludeID || !item.Checkout.Present() || item.Checkout.Claim == nil || item.Checkout.Claim.Path == "" {
			continue
		}
		abs, err := filepath.Abs(item.Checkout.Claim.Path)
		if err != nil {
			continue
		}
		assigned[abs] = true
	}
	return assigned, nil
}

type slotInfo struct {
	Index int
	Path  string
}

func listSlots(root string) ([]slotInfo, int, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	slots := []slotInfo{}
	maxIndex := 0
	for _, entry := range entries {
		if !entry.IsDir() || !model.IsManagedSlotName(entry.Name()) {
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(entry.Name(), "slot-"))
		if err != nil || n <= 0 {
			continue
		}
		if n > maxIndex {
			maxIndex = n
		}
		slots = append(slots, slotInfo{Index: n, Path: filepath.Join(root, entry.Name())})
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i].Index < slots[j].Index })
	return slots, maxIndex, nil
}

func repositoryKey(repo model.Repository) string { return model.RepositoryKey(repo) }

func expectedCheckoutBranch(m model.Manifest) string {
	return ExpectedBranch(m)
}

func (s *hostPool) ensureCheckoutBranch(ctx context.Context, m model.Manifest) error {
	if !m.Checkout.Present() || m.Checkout.Claim == nil || m.Checkout.Claim.Path == "" {
		return nil
	}
	path := m.Checkout.Claim.Path
	expected := expectedCheckoutBranch(m)
	if expected == "" {
		return nil
	}
	current, err := s.git.CurrentBranch(ctx, path)
	if err != nil {
		return fmt.Errorf("could not inspect checkout branch: %w", err)
	}
	if current != expected {
		return BranchMismatch(expected, current)
	}
	return nil
}

// keepOtherBranch reports a clean checkout released on another branch than
// the item's. The worktree shares the store's refs, so a branch keeps its
// commits by itself; a detached HEAD no ref reaches is kept under a private
// ref of the item. It returns the warnings that say so.
func (s *hostPool) keepOtherBranch(ctx context.Context, m model.Manifest, head string) ([]string, error) {
	path, expected := m.Checkout.Claim.Path, expectedCheckoutBranch(m)
	if expected == "" {
		return nil, nil
	}
	current, err := s.git.CurrentBranch(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("could not inspect checkout branch: %w", err)
	}
	if current == expected {
		return nil, nil
	}
	if current != "" {
		return []string{fmt.Sprintf("checkout was on %s, not the item's branch %s; its commits stay on that branch", current, expected)}, nil
	}
	if !gitpkg.ValidCommitSHA(head) {
		return nil, fmt.Errorf("checkout is on a detached HEAD whose commit could not be read; run `git checkout %s` in the checkout", expected)
	}
	store := m.Repository.OperationalRoot()
	reached, err := s.refs.StoreReachesCommit(ctx, store, head)
	if err != nil {
		return nil, fmt.Errorf("check the detached HEAD's commits: %w", err)
	}
	if reached {
		return []string{fmt.Sprintf("checkout was on a detached HEAD at %.12s, not the item's branch %s; its commits are on existing refs", head, expected)}, nil
	}
	ref := gitpkg.KeptRef(m.ID, head)
	if err := s.refs.KeepCommit(ctx, store, ref, head); err != nil {
		return nil, fmt.Errorf("keep the detached HEAD's commits under %s: %w", ref, err)
	}
	return []string{fmt.Sprintf("checkout was on a detached HEAD at %.12s, not the item's branch %s; its commits are kept under %s", head, expected, ref)}, nil
}

func (s *hostPool) releaseCheckout(ctx context.Context, m model.Manifest) (CheckoutRelease, error) {
	if !m.Checkout.Present() || m.Checkout.Claim == nil || m.Checkout.Claim.Path == "" {
		return CheckoutRelease{Manifest: m}, nil
	}
	if err := validateCheckoutKind(m.Checkout); err != nil {
		return CheckoutRelease{}, err
	}
	path := m.Checkout.Claim.Path
	if err := s.validateManagedCheckoutPath(path); err != nil {
		return CheckoutRelease{}, err
	}
	warnings := []string{}
	lastHead := ""
	if head, err := s.git.Head(ctx, path); err == nil && strings.TrimSpace(head) != "" {
		lastHead = head
	} else if err != nil {
		warnings = append(warnings, "could not read checkout HEAD: "+err.Error())
	}
	status, statusErr := s.git.StatusPorcelain(ctx, path)
	if statusErr != nil {
		return CheckoutRelease{}, fmt.Errorf("could not inspect checkout status: %w", statusErr)
	}
	dirty := strings.TrimSpace(status) != ""
	if dirty {
		return CheckoutRelease{}, fmt.Errorf("checkout has uncommitted changes; commit, stash, or clean before releasing the slot")
	}
	slot := s.isSlotPath(m.Repository, path)
	if !slot {
		return CheckoutRelease{}, fmt.Errorf("managed checkout %s is outside the slot directory", path)
	}
	// Nothing uncommitted: a checkout on another branch loses nothing.
	kept, err := s.keepOtherBranch(ctx, m, lastHead)
	if err != nil {
		return CheckoutRelease{}, err
	}
	warnings = append(warnings, kept...)
	m.Checkout.ClearClaim()
	return CheckoutRelease{Manifest: m, LastHead: lastHead, Dirty: dirty, Slot: slot, Warnings: warnings}, nil
}

// destroyWorktree removes a released claim's worktree slot with everything
// in it, its kept paths included, and prunes the store's record of it. Git
// removes it when it can; otherwise the directory is first moved aside,
// under a name no claim takes, then removed. The user's home directory and
// caches are the machine's, not the slot's: they are left alone.
func (s *hostPool) destroyWorktree(ctx context.Context, m model.Manifest) error {
	c := m.Checkout.Claim
	if c == nil || c.Path == "" {
		return nil
	}
	path := c.Path
	if err := s.validateManagedCheckoutPath(path); err != nil {
		return err
	}
	if !s.isSlotPath(m.Repository, path) {
		return fmt.Errorf("managed checkout %s is outside the slot directory", path)
	}
	return removeWorktreeSlot(ctx, s.git, m.Repository.OperationalRoot(), path)
}

// removeWorktreeSlot removes one worktree slot directory of a repository.
func removeWorktreeSlot(ctx context.Context, git Git, repoRoot, path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return git.PruneWorktrees(ctx, repoRoot)
	}
	gitErr := git.RemoveWorktree(ctx, repoRoot, path)
	if gitErr == nil {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return nil
		}
	}
	aside := filepath.Join(filepath.Dir(path), ".destroying-"+filepath.Base(path)+"-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err := os.Rename(path, aside); err != nil {
		if gitErr != nil {
			return fmt.Errorf("%v; and could not move it aside: %w", gitErr, err)
		}
		return fmt.Errorf("move %s aside: %w", path, err)
	}
	if err := os.RemoveAll(aside); err != nil {
		return fmt.Errorf("remove %s: %w", aside, err)
	}
	return git.PruneWorktrees(ctx, repoRoot)
}

func (s *hostPool) validateManagedCheckoutPath(path string) error {
	root, err := filepath.Abs(s.store.WorktreesDir())
	if err != nil {
		return err
	}
	got, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if got != root && !strings.HasPrefix(got, root+string(filepath.Separator)) {
		return fmt.Errorf("refusing to release unmanaged checkout path %q; expected under %q", got, root)
	}
	return nil
}

func IsSlotPathName(path string) bool { return model.IsManagedSlotName(filepath.Base(path)) }

func (s *hostPool) isSlotPath(repo model.Repository, path string) bool {
	return model.IsManagedSlotPath(s.store.WorktreesDir(), repositoryKey(repo), path)
}

func (s *hostPool) ensureReleasable(ctx context.Context, m model.Manifest) error {
	if !m.Checkout.Present() || m.Checkout.Claim == nil || m.Checkout.Claim.Path == "" {
		return nil
	}
	if err := validateCheckoutKind(m.Checkout); err != nil {
		return err
	}
	path := m.Checkout.Claim.Path
	if err := s.validateManagedCheckoutPath(path); err != nil {
		return err
	}
	// The branch the checkout is on does not matter: release keeps its
	// commits. Only uncommitted changes would be lost.
	status, err := s.git.StatusPorcelain(ctx, path)
	if err != nil {
		return fmt.Errorf("could not inspect checkout status: %w", err)
	}
	if strings.TrimSpace(status) != "" {
		return fmt.Errorf("checkout has uncommitted changes; commit, stash, or clean before closing the workspace")
	}
	return nil
}

// CommitChanges commits the checkout's uncommitted changes to the item's
// branch, so releasing the checkout keeps them. It returns the new commit, or
// "" when there was nothing to commit.
func (s *hostPool) commitChanges(ctx context.Context, m model.Manifest, message string) (string, error) {
	if !m.Checkout.Present() || m.Checkout.Claim == nil || m.Checkout.Claim.Path == "" {
		return "", nil
	}
	if err := validateCheckoutKind(m.Checkout); err != nil {
		return "", err
	}
	path := m.Checkout.Claim.Path
	if err := s.validateManagedCheckoutPath(path); err != nil {
		return "", err
	}
	status, err := s.git.StatusPorcelain(ctx, path)
	if err != nil {
		return "", fmt.Errorf("could not inspect checkout status: %w", err)
	}
	if strings.TrimSpace(status) == "" {
		return "", nil
	}
	// Changes are committed to the item's branch only, never to another.
	if expected := expectedCheckoutBranch(m); expected != "" {
		current, err := s.git.CurrentBranch(ctx, path)
		if err != nil {
			return "", fmt.Errorf("could not inspect checkout branch: %w", err)
		}
		if current != expected {
			return "", UncommittedElsewhere(expected, current)
		}
	}
	commit, err := s.git.CommitAll(ctx, path, message)
	if err != nil {
		return "", fmt.Errorf("could not commit uncommitted changes: %w", err)
	}
	return commit, nil
}

// DestroyWarmWorktrees destroys a repository's worktree slots no claim
// holds, with their kept paths, under the repository's slot-assignment lock
// so that no claim takes one meanwhile. A slot with changes to tracked
// files holds someone's work: it is left, and a warning names it. storeRoot
// is the repository's store. It returns the destroyed slots' paths.
func (s *Service) DestroyWarmWorktrees(ctx context.Context, repositoryKey, storeRoot string) ([]string, []string, error) {
	unlock := lockRepositorySlots(repositoryKey)
	defer unlock()
	pool := s.hostPool()
	slots, _, err := listSlots(filepath.Join(s.store.WorktreesDir(), repositoryKey))
	if err != nil {
		return nil, nil, err
	}
	assigned, err := pool.assignedCheckoutPaths("")
	if err != nil {
		return nil, nil, err
	}
	var destroyed, warnings []string
	for _, slot := range slots {
		if err := ctx.Err(); err != nil {
			return destroyed, warnings, err
		}
		if abs, err := filepath.Abs(slot.Path); err != nil || assigned[abs] {
			continue
		}
		status, err := s.git.StatusPorcelain(ctx, slot.Path)
		if err != nil {
			warnings = append(warnings, "slot "+filepath.Base(slot.Path)+" is unavailable; left: "+err.Error())
			continue
		}
		if trackedChanges(status) {
			warnings = append(warnings, "slot "+filepath.Base(slot.Path)+" has changes to tracked files; left")
			continue
		}
		if err := removeWorktreeSlot(ctx, s.git, storeRoot, slot.Path); err != nil {
			warnings = append(warnings, "could not destroy slot "+filepath.Base(slot.Path)+": "+err.Error())
			continue
		}
		destroyed = append(destroyed, slot.Path)
	}
	return destroyed, warnings, nil
}
