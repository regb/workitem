package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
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

func (s *Service) CheckoutCreate(ctx context.Context, opts contract.ResolveOptions) (CheckoutCreateResult, error) {
	m, err := s.resolve(ctx, opts)
	if err != nil {
		return CheckoutCreateResult{}, err
	}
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
		if err := s.slot(m).Ensure(ctx); err == nil {
			if m, err = s.seedClone(ctx, m); err != nil {
				return CheckoutCreateResult{}, fmt.Errorf("seed clone: %w", err)
			}
			if err := s.ensureCheckoutBranch(ctx, m); err != nil {
				warnings = append(warnings, err.Error())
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

func (s *Service) EnsureCheckout(ctx context.Context, opts contract.ResolveOptions, m model.Manifest, create bool) (model.Manifest, []string, error) {
	if err := validateCheckoutKind(m.Checkout); err != nil {
		return model.Manifest{}, nil, err
	}

	warnings := []string{}
	if m.Checkout.Claim != nil {
		var err error
		var placed []string
		m, placed, err = s.ensurePlacement(ctx, m)
		warnings = append(warnings, placed...)
		if err != nil {
			return m, warnings, err
		}
		if m, err = s.seedClone(ctx, m); err != nil {
			return m, warnings, fmt.Errorf("seed clone: %w", err)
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
	} else if err := s.slot(m).Ensure(ctx); err != nil {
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
	return m, warnings, nil
}

func (s *Service) Release(ctx context.Context, opts contract.ResolveOptions) (ReleaseResult, error) {
	m, err := s.resolve(ctx, opts)
	if err != nil {
		return ReleaseResult{}, err
	}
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
	released, err := s.ReleaseCheckout(ctx, m)
	if err != nil {
		return ReleaseResult{}, err
	}
	closed := released.Manifest
	if hadCheckout {
		now := s.now()
		closed.UpdatedAt = now
		if err := s.store.SaveManifest(ctx, closed); err != nil {
			return ReleaseResult{}, err
		}
		_ = s.store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, now, "workspace.released", map[string]any{"claim_id": previousClaim.ID, "claim_generation": previousClaim.Generation, "executor": previousClaim.Executor, "state": m.State}))
	}
	return ReleaseResult{WorkItemID: m.ID, Changed: hadCheckout, Manifest: closed, Warnings: released.Warnings}, nil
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

func (s *Service) ReleaseCheckout(ctx context.Context, m model.Manifest) (CheckoutRelease, error) {
	if IsClone(m) {
		claim := *m.Checkout.Claim
		released, err := s.releaseClone(ctx, m)
		if err != nil {
			return released, err
		}
		parked, err := s.releasePlacement(ctx, m)
		released.Warnings = append(released.Warnings, parked...)
		if err != nil {
			return CheckoutRelease{}, &PlacementReleaseError{Err: err}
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
	parked, err := s.releasePlacement(ctx, m)
	released.Warnings = append(released.Warnings, parked...)
	if err != nil {
		return CheckoutRelease{}, &PlacementReleaseError{Err: err}
	}
	return released, nil
}
