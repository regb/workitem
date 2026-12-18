package workspace

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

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
	// Exports are only as safe as the store's object checks.
	if err := g.CheckExportObjectChecks(ctx); err != nil {
		return slotAssignment{}, err
	}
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
// A warm slot's clone is reset for the claim first, keeping only its
// objects, and its checkout cleaned but the repository's keep paths; the
// claim records what that removed, and is saved.
func (s *Service) seedClone(ctx context.Context, m model.Manifest) (model.Manifest, error) {
	if !IsClone(m) {
		return m, nil
	}
	slot, ok := s.slot(m).(*cloneSlot)
	if !ok {
		return m, fmt.Errorf("clone claim has no clone slot")
	}
	if base, err := slot.git().StoreRef(ctx, slot.store(), slot.refs().Base()); err != nil || base != "" {
		return m, err
	}
	var keep []string
	if m.Checkout.Claim.Placement.Reused {
		var err error
		if keep, err = s.keep(ctx, m); err != nil {
			return m, err
		}
	}
	removed, err := slot.Seed(ctx, keep)
	if err != nil {
		return m, err
	}
	if m.Checkout.Claim.Placement.Reused {
		m.Checkout.Claim.Reuse = model.NewSlotReuse(removed, keep)
		if err := s.store.SaveManifest(ctx, m); err != nil {
			return m, err
		}
	}
	return m, nil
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

// dropCloneRefs removes a released claim's slot refs from the store. They
// are the only thing holding commits the export fence kept out of the
// item's branch, so they go only when the branch contains the last exported
// head. releaseClone guarantees that today (it refuses a slot that is
// behind); the check keeps the coupling from breaking silently.
func (s *Service) dropCloneRefs(ctx context.Context, m model.Manifest, claim model.WorkspaceClaim) error {
	g, store, refs := s.cloneGit(), m.Repository.OperationalRoot(), gitpkg.SlotNamespace(m.ID, claim.Generation)
	head, err := g.StoreRef(ctx, store, refs.Head())
	if err != nil {
		return err
	}
	if head != "" {
		branch := strings.TrimSpace(m.Checkout.Specification.Branch)
		current, err := g.StoreRef(ctx, store, "refs/heads/"+branch)
		if err != nil {
			return err
		}
		contains := current == head
		if !contains && current != "" {
			if contains, err = g.IsAncestor(ctx, store, head, current); err != nil {
				return err
			}
		}
		if !contains {
			return fmt.Errorf("the item's branch %s does not contain the slot's last export %s; kept %s", branch, head, refs.Prefix)
		}
	}
	return g.DeleteStoreRefs(ctx, store, refs)
}

// AbandonClone clears a clone's claim without its checks: a forced close of
// a slot that cannot be reached or checked. It tries one export, bounded in
// time, so that a slot still answering keeps its uncommitted work in the
// snapshot ref; whether or not that works, the claim's refs stay in the
// store, so its last export (head and snapshot) remains reachable, and the
// warning names it. With destroy, or for an item that asked for a fresh
// slot, the slot is then destroyed, as its release would: the refs keep
// what the slot last exported, so destroying it loses nothing more, and a
// VM left read-only does not linger as an orphan. A destroy that fails is
// a warning, the claim is released all the same, and the slot is left for
// collection; without destroy it is left for collection.
func (s *Service) AbandonClone(ctx context.Context, m model.Manifest, destroy bool) (CheckoutRelease, error) {
	if !IsClone(m) {
		return CheckoutRelease{}, fmt.Errorf("claim is not a clone slot")
	}
	claim := *m.Checkout.Claim
	var warnings []string
	if slot, err := s.cloneSlotOf(m); err == nil && slot.Path() != "" {
		exportCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if _, err := slot.Export(exportCtx); err != nil {
			warnings = append(warnings, "could not export the clone slot: "+err.Error())
		}
		cancel()
	}
	g, store, refs := s.cloneGit(), m.Repository.OperationalRoot(), gitpkg.SlotNamespace(m.ID, claim.Generation)
	head, headErr := g.StoreRef(ctx, store, refs.Head())
	snapshot, snapshotErr := g.StoreRef(ctx, store, refs.Snapshot())
	var kept string
	switch {
	case headErr != nil || snapshotErr != nil:
		kept = fmt.Sprintf("its export refs under %s are kept but could not be read: %v", refs.Prefix, errors.Join(headErr, snapshotErr))
	case head == "":
		kept = "it was never exported; anything not on its branch stays only in the slot"
	default:
		kept = fmt.Sprintf("its last export is kept in the store under %s: head %s, snapshot %s", refs.Prefix, head, snapshot)
	}
	destroy = destroy || m.Checkout.Specification.FreshSlot
	left, destroyed := "; the slot remains for collection", false
	if destroy {
		if err := s.destroyPlacement(ctx, m); err != nil {
			left = fmt.Sprintf("; could not destroy slot %s (%v); it remains for collection", claim.Placement.SlotID, err)
		} else {
			left, destroyed = fmt.Sprintf("; destroyed slot %s", claim.Placement.SlotID), true
		}
	}
	m.Checkout.ClearClaim()
	warnings = append(warnings, "forced close released the clone slot without its checks; "+kept+left)
	return CheckoutRelease{Manifest: m, LastHead: head, Slot: true, Destroyed: destroyed, Warnings: warnings}, nil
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
	// The commit the store received, not the one the slot named.
	return exported.Head, nil
}
