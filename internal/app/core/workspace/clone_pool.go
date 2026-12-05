package workspace

import (
	"context"
	"fmt"
	"path"
	"strings"

	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
)

// A clone slot has no host worktree: its claim reserves the driver's slot,
// whose create returns the root; the checkout is the clone in it. Nothing of
// the host worktree pool is used.

func (s *Service) cloneGit() gitpkg.Client {
	if configured, ok := s.git.(interface{ Executable() string }); ok {
		return gitpkg.New(configured.Executable())
	}
	return gitpkg.New("git")
}

// assignClone makes the claim of a clone slot. Its path is set once the
// driver has created the slot. The item's branch is created in the store
// from its starting commit if it does not exist yet.
func (s *Service) assignClone(ctx context.Context, m model.Manifest) (slotAssignment, error) {
	branch := strings.TrimSpace(m.Checkout.Specification.Branch)
	if branch == "" {
		return slotAssignment{}, fmt.Errorf("cannot assign checkout: implementation branch is missing")
	}
	store := m.Repository.OperationalRoot()
	g := s.cloneGit()
	head, err := g.StoreRef(ctx, store, "refs/heads/"+branch)
	if err != nil {
		return slotAssignment{}, err
	}
	source := "clone of branch " + branch
	if head == "" {
		start := strings.TrimSpace(m.Repository.CreatedFromCommit)
		if !gitpkg.ValidCommitSHA(start) {
			return slotAssignment{}, fmt.Errorf("cannot assign checkout: no created-from commit recorded")
		}
		if err := g.UpdateStoreRefs(ctx, store, []gitpkg.RefUpdate{{Ref: "refs/heads/" + branch, New: start, Old: gitpkg.RefAbsent}}); err != nil {
			return slotAssignment{}, fmt.Errorf("create branch %s: %w", branch, err)
		}
		source = "clone of new branch " + branch + " from " + start
	}
	if m.Checkout.Claim != nil || m.Checkout.ClaimGeneration == ^uint64(0) {
		return slotAssignment{}, fmt.Errorf("cannot prepare an occupied or exhausted checkout claim")
	}
	if _, err := m.Checkout.AssignNewClaim(m.Checkout.Specification.Executor, repositoryKey(m.Repository), "", ""); err != nil {
		return slotAssignment{}, err
	}
	return slotAssignment{Manifest: m, Source: source}, nil
}

// clonePath is the checkout inside a created slot.
func clonePath(root string) string {
	if root == "" {
		return ""
	}
	return path.Join(root, CloneCheckoutDir)
}

// seedClone seeds a clone slot once: its base ref records a finished seed.
func (s *Service) seedClone(ctx context.Context, m model.Manifest) error {
	if !IsClone(m) {
		return nil
	}
	slot, ok := s.slot(m).(*cloneSlot)
	if !ok {
		return fmt.Errorf("clone claim has no clone slot")
	}
	if base, err := slot.git().StoreRef(ctx, slot.store(), slot.refs().Base()); err != nil || base != "" {
		return err
	}
	return slot.Seed(ctx)
}

func (s *Service) cloneSlotOf(m model.Manifest) (*cloneSlot, error) {
	slot, ok := s.slot(m).(*cloneSlot)
	if !ok {
		return nil, fmt.Errorf("claim is not a clone slot")
	}
	return slot, nil
}

// ensureCloneReleasable checks the clone through the slot: on the item's
// branch, nothing uncommitted, no operation in progress.
func (s *Service) ensureCloneReleasable(ctx context.Context, m model.Manifest) error {
	if SlotDestroying(m) {
		return nil
	}
	slot, err := s.cloneSlotOf(m)
	if err != nil {
		return err
	}
	status, err := slot.Status(ctx)
	if err != nil {
		return err
	}
	if status.Git.BranchError != nil {
		return fmt.Errorf("could not inspect checkout branch: %w", status.Git.BranchError)
	}
	if status.Git.CurrentBranch != status.Git.ExpectedBranch {
		return fmt.Errorf("checkout branch mismatch in slot: expected %s, found %s; repair the clone before continuing", status.Git.ExpectedBranch, status.Git.CurrentBranch)
	}
	if status.Git.StatusError != nil {
		return fmt.Errorf("could not inspect checkout status: %w", status.Git.StatusError)
	}
	if status.Git.Dirty {
		return fmt.Errorf("checkout has uncommitted changes; commit, stash, or clean before closing the workspace")
	}
	return GitOperations(slot).EnsureNoOperationInProgress(ctx, "release")
}

// releaseClone exports the clone, requires the item's branch to hold its
// head, and clears the claim. A claim already destroying skips the slot,
// which runs no more commands: its checks passed before the destroy began.
func (s *Service) releaseClone(ctx context.Context, m model.Manifest) (CheckoutRelease, error) {
	warnings := []string{}
	lastHead := ""
	if !SlotDestroying(m) {
		if err := s.ensureCloneReleasable(ctx, m); err != nil {
			return CheckoutRelease{}, err
		}
		slot, err := s.cloneSlotOf(m)
		if err != nil {
			return CheckoutRelease{}, err
		}
		exported, err := slot.Export(ctx)
		if err != nil {
			return CheckoutRelease{}, err
		}
		if exported.Behind {
			return CheckoutRelease{}, fmt.Errorf("the item's branch has commits the slot lacks; rebase onto origin/self in the slot and retry")
		}
		lastHead = exported.Head
	}
	m.Checkout.ClearClaim()
	return CheckoutRelease{Manifest: m, LastHead: lastHead, Slot: true, Warnings: warnings}, nil
}

// dropCloneRefs removes a released claim's slot refs from the store; the
// item's branch holds what was exported.
func (s *Service) dropCloneRefs(ctx context.Context, m model.Manifest, claim model.WorkspaceClaim) error {
	return s.cloneGit().DeleteStoreRefs(ctx, m.Repository.OperationalRoot(), gitpkg.SlotNamespace(m.ID, claim.Generation))
}

// commitClone commits the clone's changes in the slot, then exports them.
func (s *Service) commitClone(ctx context.Context, m model.Manifest, message string) (string, error) {
	slot, err := s.cloneSlotOf(m)
	if err != nil {
		return "", err
	}
	status, err := slot.Status(ctx)
	if err != nil {
		return "", err
	}
	if status.Git.CurrentBranch != status.Git.ExpectedBranch {
		return "", fmt.Errorf("checkout branch mismatch in slot: expected %s, found %s", status.Git.ExpectedBranch, status.Git.CurrentBranch)
	}
	if status.Git.StatusError != nil {
		return "", status.Git.StatusError
	}
	if !status.Git.Dirty {
		return "", nil
	}
	commit, err := GitOperations(slot).CommitAll(ctx, message)
	if err != nil {
		return "", fmt.Errorf("could not commit uncommitted changes: %w", err)
	}
	exported, err := slot.Export(ctx)
	if err != nil {
		return commit, err
	}
	if exported.Behind {
		return commit, fmt.Errorf("committed %s in the slot, but the item's branch has commits the slot lacks; rebase onto origin/self", commit)
	}
	return commit, nil
}
