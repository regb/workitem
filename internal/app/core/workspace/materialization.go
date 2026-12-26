package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
)

type CheckoutCreateResult struct {
	WorkItemID string         `json:"work_item_id"`
	Checkout   model.Checkout `json:"checkout"`
	Source     string         `json:"source"`
	Manifest   model.Manifest `json:"manifest"`
	Warnings   []string       `json:"warnings"`
}

type EnsureResult struct {
	WorkItemID string
	Manifest   model.Manifest
	Warnings   []string
}

type ReleaseResult struct {
	WorkItemID string         `json:"work_item_id"`
	Changed    bool           `json:"changed"`
	Manifest   model.Manifest `json:"manifest"`
	Warnings   []string       `json:"warnings"`
}

func (s *Service) CheckoutCreate(ctx context.Context, opts contract.ResolveOptions) (_ CheckoutCreateResult, err error) {
	m, err := s.resolve(ctx, opts)
	if err != nil {
		return CheckoutCreateResult{}, err
	}
	defer func() { err = s.explainFailure(m, err) }()
	if err := validateCheckoutKind(m.Checkout); err != nil {
		return CheckoutCreateResult{}, err
	}
	profile, err := s.placementProfile(ctx, m)
	if err != nil {
		return CheckoutCreateResult{}, err
	}
	if m.State == model.StateClosed {
		return CheckoutCreateResult{}, fmt.Errorf("work item %s is closed; run `wi state set backlog --item %s` before creating workspace resources", m.ID, m.ID)
	}
	warnings := []string{}
	if m.Checkout.Present() && m.Checkout.Claim != nil {
		var placed []string
		m, placed, err = s.ensurePlacement(ctx, m)
		warnings = append(warnings, placed...)
		if err != nil {
			return CheckoutCreateResult{}, err
		}
		err := s.slot(m).Ensure(ctx)
		cleared, dropped, lost, dropErr := s.dropLostSlot(ctx, m, err)
		warnings = append(warnings, dropped...)
		if dropErr != nil {
			return CheckoutCreateResult{}, dropErr
		}
		if lost {
			m = cleared
		} else if err == nil {
			if m, err = s.seedClone(ctx, m); err != nil {
				return CheckoutCreateResult{}, fmt.Errorf("seed clone: %w", err)
			}
			if err := s.ensureCheckoutBranch(ctx, m); err != nil {
				warnings = append(warnings, err.Error())
			}
			var restored []string
			m, restored, err = s.RestoreMoved(ctx, m)
			warnings = append(warnings, restored...)
			if err != nil {
				return CheckoutCreateResult{}, err
			}
			return CheckoutCreateResult{WorkItemID: m.ID, Checkout: m.Checkout, Source: "already present", Manifest: m, Warnings: warnings}, nil
		} else if !os.IsNotExist(err) {
			return CheckoutCreateResult{}, fmt.Errorf("inspect checkout path: %w", err)
		} else {
			warnings = append(warnings, "recorded checkout path is missing; assigning a new claim")
			m.Checkout.ClearClaim()
		}
	}
	// Choosing a free slot, switching it to the item's branch and saving the
	// claim happen as one step per repository: two items starting at once
	// would otherwise both see the same slot free and share it. The driver's
	// create runs after the reservation is saved, outside that lock, so a
	// slow create does not hold back every claim in the repository.
	unlock := lockRepositorySlots(repositoryKey(m.Repository))
	// A profile's pool limit spans repositories: its own lock holds back
	// its other claims until this one is saved or refused.
	release, held, err := s.holdPoolLimit(m, profile)
	if err != nil {
		unlock()
		return CheckoutCreateResult{}, err
	}
	previous := unlock
	unlock = func() { release(); previous() }
	var assigned slotAssignment
	if profile.CheckoutMode == "clone" && profile.Driver != "host" {
		assigned, err = s.assignClone(ctx, m)
	} else {
		assigned, err = s.hostPool().assignSlot(ctx, m)
	}
	if err != nil {
		unlock()
		return CheckoutCreateResult{}, err
	}
	m, warnings = assigned.Manifest, append(warnings, assigned.Warnings...)
	retired, err := s.pinPlacement(ctx, &m, profile, held)
	if err != nil {
		unlock()
		return CheckoutCreateResult{}, err
	}
	refuse := func(err error) (CheckoutCreateResult, error) {
		unlock()
		retired.destroy(ctx, s, false)
		return CheckoutCreateResult{}, err
	}
	if err := refuseCollecting(m.Checkout.Claim.Placement); err != nil {
		return refuse(err)
	}
	// A slot is never saved as two items' checkout.
	if m.Checkout.Claim.Path != "" {
		if taken, err := s.hostPool().assignedCheckoutPaths(m.ID); err != nil {
			return refuse(err)
		} else if path, _ := filepath.Abs(m.Checkout.Claim.Path); taken[path] {
			return refuse(fmt.Errorf("slot %s is already another item's checkout; retry", filepath.Base(path)))
		}
	}
	m.UpdatedAt = s.now()
	err = s.store.SaveManifest(ctx, m)
	unlock()
	warnings = append(warnings, retired.destroy(ctx, s, err == nil)...)
	if err != nil {
		return CheckoutCreateResult{}, err
	}
	// From here the reservation is durable: a failed create or seed is
	// retried by the next claim of the same item, with the same slot.
	m, placed, err := s.ensurePlacement(ctx, m)
	warnings = append(warnings, placed...)
	if err != nil {
		return CheckoutCreateResult{}, err
	}
	if m, err = s.seedClone(ctx, m); err != nil {
		return CheckoutCreateResult{}, fmt.Errorf("seed clone: %w", err)
	}
	if IsClone(m) {
		warnings = append(warnings, reuseWarning(m, m.Checkout.Claim.Placement.SlotID)...)
	}
	now := s.now()
	m.UpdatedAt = now
	if err := s.store.SaveManifest(ctx, m); err != nil {
		return CheckoutCreateResult{}, err
	}
	assignedEvent := map[string]any{"claim_id": m.Checkout.Claim.ID, "claim_generation": m.Checkout.Claim.Generation, "executor": m.Checkout.Claim.Executor, "path": s.slot(m).Path(), "source": assigned.Source, "branch": m.Checkout.Specification.Branch}
	if reuse := m.Checkout.Claim.Reuse; reuse != nil {
		assignedEvent["reused"], assignedEvent["removed_count"] = true, reuse.RemovedCount
	}
	if err := s.store.AppendEvent(ctx, m.ID, model.NewEvent(now, "checkout.assigned", "wi", assignedEvent)); err != nil {
		warnings = append(warnings, "could not append checkout.assigned event: "+err.Error())
	}
	m, restored, err := s.RestoreMoved(ctx, m)
	warnings = append(warnings, restored...)
	if err != nil {
		return CheckoutCreateResult{}, err
	}
	return CheckoutCreateResult{WorkItemID: m.ID, Checkout: m.Checkout, Source: assigned.Source, Manifest: m, Warnings: warnings}, nil
}

func (s *Service) Ensure(ctx context.Context, opts contract.ResolveOptions) (EnsureResult, error) {
	m, err := s.resolve(ctx, opts)
	if err != nil {
		return EnsureResult{}, err
	}
	if m.State == model.StateClosed {
		return EnsureResult{}, fmt.Errorf("work item %s is closed; set it to backlog before ensuring a workspace", m.ID)
	}
	m, warnings, err := s.EnsureCheckout(ctx, opts, m, true)
	return EnsureResult{WorkItemID: m.ID, Manifest: m, Warnings: warnings}, err
}

func (s *Service) EnsureCheckout(ctx context.Context, opts contract.ResolveOptions, m model.Manifest, create bool) (_ model.Manifest, _ []string, err error) {
	defer func() { err = s.explainFailure(m, err) }()
	if err := validateCheckoutKind(m.Checkout); err != nil {
		return model.Manifest{}, nil, err
	}

	warnings := []string{}
	var available error
	if m.Checkout.Claim != nil {
		var err error
		var placed []string
		m, placed, err = s.ensurePlacement(ctx, m)
		warnings = append(warnings, placed...)
		if err != nil {
			return m, warnings, err
		}
		available = s.slot(m).Ensure(ctx)
		if create {
			var dropped []string
			m, dropped, _, err = s.dropLostSlot(ctx, m, available)
			warnings = append(warnings, dropped...)
			if err != nil {
				return m, warnings, err
			}
		}
		if m.Checkout.Claim != nil && available == nil {
			if m, err = s.seedClone(ctx, m); err != nil {
				return m, warnings, fmt.Errorf("seed clone: %w", err)
			}
		}
	}
	if !m.Checkout.Present() || m.Checkout.Claim == nil {
		if !create {
			return model.Manifest{}, warnings, fmt.Errorf("checkout is absent; run `wi workspace ensure` first")
		}
		created, err := s.CheckoutCreate(ctx, opts)
		if err != nil {
			return model.Manifest{}, warnings, err
		}
		m, warnings = created.Manifest, append(warnings, created.Warnings...)
	} else if err := available; err != nil {
		if !os.IsNotExist(err) {
			return model.Manifest{}, warnings, fmt.Errorf("checkout path is unavailable: %w", err)
		}
		if !create {
			return model.Manifest{}, warnings, fmt.Errorf("checkout path is missing; run `wi workspace ensure` first")
		}
		created, err := s.CheckoutCreate(ctx, opts)
		if err != nil {
			return model.Manifest{}, warnings, err
		}
		m, warnings = created.Manifest, append(warnings, created.Warnings...)
	}
	if err := s.ensureCheckoutBranch(ctx, m); err != nil {
		warnings = append(warnings, err.Error())
	}
	m, restored, err := s.RestoreMoved(ctx, m)
	return m, append(warnings, restored...), err
}

// Release releases the item's claim when its checkout is clean. With
// destroy, or for an item that asked for a fresh slot, the slot is
// destroyed instead of kept for the next claim. A slot destroy that fails
// once the claim is released is a partial outcome: the release is saved
// and the error, a *SlotDestroyError, reported with it.
func (s *Service) Release(ctx context.Context, opts contract.ResolveOptions, destroy bool) (_ ReleaseResult, err error) {
	m, err := s.resolve(ctx, opts)
	if err != nil {
		return ReleaseResult{}, err
	}
	defer func() { err = s.explainFailure(m, err) }()
	if runtime, err := s.store.LoadAgentRuntime(m.ID); err != nil {
		return ReleaseResult{}, err
	} else if s.ownership != nil && s.ownership(runtime) {
		return ReleaseResult{}, fmt.Errorf("agent runtime %s is still active; run `wi agent runtime stop --item %s`, wait for it to exit, then release the workspace", runtime.ID, m.ID)
	}
	if s.tmux != nil && strings.TrimSpace(m.TerminalSessionName()) != "" {
		exists, err := s.tmux.HasSession(ctx, m.TerminalSessionName())
		if err != nil {
			return ReleaseResult{}, fmt.Errorf("could not inspect optional terminal before releasing workspace: %w", err)
		}
		if exists {
			return ReleaseResult{}, fmt.Errorf("terminal session %s is still present; run `wi terminal close --item %s` before releasing the workspace", m.TerminalSessionName(), m.ID)
		}
	}
	if err := s.EnsureReleasable(ctx, m); err != nil {
		return ReleaseResult{}, err
	}
	hadCheckout := m.Checkout.Present() && m.Checkout.Claim != nil
	var previousClaim *model.WorkspaceClaim
	if hadCheckout {
		claim := *m.Checkout.Claim
		previousClaim = &claim
	}
	released, err := s.ReleaseCheckout(ctx, m, destroy)
	var destroyErr *SlotDestroyError
	if err != nil && !errors.As(err, &destroyErr) {
		return ReleaseResult{}, err
	}
	closed := released.Manifest
	if hadCheckout {
		now := s.now()
		closed.UpdatedAt = now
		if err := s.store.SaveManifest(ctx, closed); err != nil {
			return ReleaseResult{}, err
		}
		_ = s.store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, now, "workspace.released", releasedEvent(previousClaim, m.State, released.Destroyed)))
	}
	result := ReleaseResult{WorkItemID: m.ID, Changed: hadCheckout, Manifest: closed, Warnings: released.Warnings}
	if destroyErr != nil {
		return result, destroyErr
	}
	return result, nil
}

func (s *Service) EnsureReleasable(ctx context.Context, m model.Manifest) error {
	if IsClone(m) {
		return s.ensureCloneReleasable(ctx, m)
	}
	return s.hostPool().ensureReleasable(ctx, m)
}

// CommitChanges retains uncommitted work before releasing a claim.
func (s *Service) CommitChanges(ctx context.Context, m model.Manifest, message string) (string, error) {
	if !m.Checkout.Present() || m.Checkout.Claim == nil {
		return "", nil
	}
	if IsClone(m) {
		return s.commitClone(ctx, m, message)
	}
	if _, err := s.slot(m).Export(ctx); err != nil {
		return "", err
	}
	return s.hostPool().commitChanges(ctx, m, message)
}

func validateCheckoutKind(checkout model.Checkout) error {
	if checkout.Specification.Kind != model.WorkspaceKindManagedSlot {
		return fmt.Errorf("unsupported checkout kind %q", checkout.Specification.Kind)
	}
	return nil
}

// ReleaseCheckout releases the item's claim on its slot. The slot is kept
// warm for the next claim, or destroyed: when destroy is asked, when the
// item asked for a fresh slot, or when its driver cannot keep slots. A host
// worktree destroyed is removed with everything in it, kept paths
// included; the next claim adds a new one from the store. A worktree that
// cannot be removed once the claim is released is reported as a
// *SlotDestroyError with the released result: the claim's release stands.
func (s *Service) ReleaseCheckout(ctx context.Context, m model.Manifest, destroy bool) (_ CheckoutRelease, err error) {
	defer func() { err = s.explainFailure(m, err) }()
	destroy = destroy || m.Checkout.Specification.FreshSlot
	if IsClone(m) {
		claim := *m.Checkout.Claim
		released, err := s.releaseClone(ctx, m)
		if err != nil {
			return released, err
		}
		capped := ""
		if !destroy && Pooled(m) && claim.Placement.State == "ready" {
			decision, warning := s.decideWarm(ctx, m)
			defer decision.done()
			released.Warnings = append(released.Warnings, warning...)
			destroy, capped = !decision.keep, decision.reason
		}
		parked, err := s.releasePlacement(ctx, m, destroy)
		released.Warnings = append(released.Warnings, parked...)
		if err != nil {
			return CheckoutRelease{}, &PlacementReleaseError{Err: err}
		}
		released.Destroyed = destroy || !Pooled(m)
		switch {
		case capped != "":
			released.Warnings = append(released.Warnings, capped)
		case destroy:
			released.Warnings = append(released.Warnings, fmt.Sprintf("destroyed slot %s; the next claim gets a new one", claim.Placement.SlotID))
		}
		if err := s.dropCloneRefs(ctx, m, claim); err != nil {
			released.Warnings = append(released.Warnings, "could not remove the slot's refs from the store: "+err.Error())
		}
		return released, nil
	}
	if m.Checkout.Present() && m.Checkout.Claim != nil {
		if _, err := s.slot(m).Export(ctx); err != nil {
			return CheckoutRelease{}, err
		}
	}
	released, err := s.hostPool().releaseCheckout(ctx, m)
	if err != nil {
		return released, err
	}
	// The worktree passed its checks and will be released: what its agent
	// and commands left running ends before another item takes it. A driver's
	// slot ends its own.
	if s.endLeftovers != nil && released.Slot {
		released.Warnings = append(released.Warnings, s.endLeftovers(ctx, m.Checkout.Claim.ID)...)
	}
	capped := ""
	if !destroy && released.Slot {
		decision, warning := s.decideWarm(ctx, m)
		defer decision.done()
		released.Warnings = append(released.Warnings, warning...)
		destroy, capped = !decision.keep, decision.reason
	}
	parked, err := s.releasePlacement(ctx, m, destroy)
	released.Warnings = append(released.Warnings, parked...)
	if err != nil {
		return CheckoutRelease{}, &PlacementReleaseError{Err: err}
	}
	if destroy && released.Slot {
		if err := s.hostPool().destroyWorktree(ctx, m); err != nil {
			return released, &SlotDestroyError{Slot: m.Checkout.Claim.Slot, Err: err}
		}
		released.Destroyed = true
		if capped == "" {
			capped = fmt.Sprintf("destroyed slot %s; the next claim gets a new one", m.Checkout.Claim.Slot)
		}
		released.Warnings = append(released.Warnings, capped)
	} else if released.Slot {
		// A warm worktree does not stay on the item's branch, which may
		// advance without it: in a clone slot the item moves to, say.
		if _, _, err := runMoveScript(ctx, s.moveSlot(m), detachScript); err != nil {
			released.Warnings = append(released.Warnings, "the released worktree is still on the item's branch: "+err.Error())
		}
	}
	return released, nil
}

// decideWarm decides whether a released slot stays warm within its
// profile's warm limit: a clone's driver slot by the profile's driver
// slots, a worktree (and the driver slot that follows it) by the
// repository's worktrees. A decision that cannot be made keeps the slot,
// with a warning: the limit is a bound on idle slots, not a reason to fail
// a release.
func (s *Service) decideWarm(ctx context.Context, m model.Manifest) (warmDecision, []string) {
	var decision warmDecision
	var err error
	if IsClone(m) {
		p := m.Checkout.Claim.Placement
		var backend *placement.Backend
		if backend, err = s.registry.Driver(p.Driver, p.Config, p.DriverCommand, p.DriverPath); err == nil {
			decision, err = s.decideWarmSlot(ctx, m, backend)
		}
	} else {
		decision, err = s.decideWarmWorktree(ctx, m)
	}
	if err != nil {
		return warmDecision{keep: true, done: func() {}}, []string{"could not check the warm limit; kept the slot warm: " + err.Error()}
	}
	return decision, nil
}

// SlotDestroyError reports a slot that could not be destroyed after its
// claim was released and the item's work kept: the release stands, and the
// slot remains for collection.
type SlotDestroyError struct {
	Slot string
	Err  error
}

func (e *SlotDestroyError) Error() string {
	return fmt.Sprintf("released the claim and kept its work, but could not destroy slot %s: %v; remove it with wi placement collect --profile local", e.Slot, e.Err)
}
func (e *SlotDestroyError) Unwrap() error { return e.Err }

// releasedEvent is the data of a workspace.released event.
func releasedEvent(claim *model.WorkspaceClaim, state string, destroyed bool) map[string]any {
	data := map[string]any{"claim_id": claim.ID, "claim_generation": claim.Generation, "executor": claim.Executor, "state": state}
	if destroyed {
		data["slot_destroyed"] = true
	}
	return data
}
