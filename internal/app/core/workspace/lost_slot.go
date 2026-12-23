package workspace

import (
	"context"
	"errors"
	"fmt"

	"github.com/regb/workitem/internal/model"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// SlotMissingError is a claimed slot its driver says for certain is gone,
// not one that cannot be reached.
type SlotMissingError struct {
	SlotID, Reason string
	// Ephemeral: the driver does not claim that its slots persist, as a
	// cluster's pods do not. Losing one is part of its use, and the next
	// start gets another; a persistent slot that is missing may come back,
	// with the disk it is on, and is a person's to give up.
	Ephemeral bool
}

func (e *SlotMissingError) Error() string {
	text := fmt.Sprintf("claimed slot %s is missing", e.SlotID)
	if e.Reason != "" {
		text += " (" + e.Reason + ")"
	}
	if e.Ephemeral {
		return text + "; what it had not exported is lost. Start the item's agent again to go on in a new slot from its branch, or close or shelve it with --force"
	}
	return text + "; retry or release the claim"
}

// MissingSlot returns a *SlotMissingError for a slot that is gone, to say so
// rather than what then failed in it.
func MissingSlot(ctx context.Context, slot Slot) error {
	clone, ok := slot.(*cloneSlot)
	if !ok {
		return nil
	}
	backend, err := clone.direct.backend()
	if err != nil {
		return nil
	}
	status, err := clone.direct.SlotState(ctx)
	if err != nil || status.State != slotprotocol.StateMissing {
		return nil
	}
	return clone.direct.missing(ctx, backend, status)
}

// SlotLost says what became of a claim whose slot was lost.
type SlotLost struct {
	SlotID, Reason string
	// Branch is what the next slot is made from.
	Branch string
	// Changes are the paths with uncommitted changes in the slot's last
	// export, which the store keeps as Snapshot.
	Snapshot string
	Changes  []string
	// Unmerged is a head the slot exported that its branch does not
	// contain.
	Unmerged string
}

func (l SlotLost) String() string {
	text := fmt.Sprintf("slot %s was lost", l.SlotID)
	if l.Reason != "" {
		text += " (" + l.Reason + ")"
	}
	text += fmt.Sprintf(": the item gets a new slot from its branch %s, without what was not committed", l.Branch)
	if len(l.Changes) > 0 {
		text += fmt.Sprintf("; the store keeps the uncommitted changes of its last export in commit %s", l.Snapshot)
	}
	if l.Unmerged != "" {
		text += fmt.Sprintf("; its commits up to %s, which the branch lacks, are kept in the store", l.Unmerged)
	}
	return text
}

// WithSlotLost supplies what is told of a claim whose slot was lost.
func (s *Service) WithSlotLost(tell func(context.Context, model.Manifest, SlotLost)) *Service {
	s.slotLost = tell
	return s
}

// dropLostSlot gives up the claim of a clone slot that is missing, when
// missing says that it is one of a driver whose slots come and go, so that
// the item is assigned a new one from its branch. The lost claim's refs stay
// in the store: they hold its last export. It reports whether it did.
func (s *Service) dropLostSlot(ctx context.Context, m model.Manifest, missing error) (model.Manifest, []string, bool, error) {
	var lost *SlotMissingError
	if !errors.As(missing, &lost) || !lost.Ephemeral || !IsClone(m) {
		return m, nil, false, nil
	}
	// Its agent went with the slot; the process that supervises it on this
	// host ends once it finds out, and must not find another claim instead.
	runtime, err := s.store.LoadAgentRuntime(m.ID)
	if err != nil {
		return m, nil, false, err
	}
	if s.ownership != nil && s.ownership(runtime) {
		return m, nil, false, fmt.Errorf("%w; its agent is still ending: retry in a moment", missing)
	}
	claim := *m.Checkout.Claim
	told := SlotLost{SlotID: lost.SlotID, Reason: lost.Reason, Branch: ExpectedBranch(m)}
	var warnings []string
	if err := s.describeLost(ctx, m, &told); err != nil {
		warnings = append(warnings, "could not read the lost slot's last export: "+err.Error())
	}
	// An evicted pod is gone to wi, but may still be listed.
	p := claim.Placement
	if backend, err := s.registry.Driver(p.Driver, p.Config, p.DriverCommand, p.DriverPath); err != nil {
		warnings = append(warnings, fmt.Sprintf("could not remove what is left of slot %s: %v; it remains for collection", p.SlotID, err))
	} else if err := backend.Destroy(ctx, p.Handle); err != nil {
		warnings = append(warnings, fmt.Sprintf("could not remove what is left of slot %s: %v; it remains for collection", p.SlotID, err))
	}
	m.Checkout.ClearClaim()
	now := s.now()
	m.UpdatedAt = now
	if err := s.store.SaveManifest(ctx, m); err != nil {
		return m, warnings, false, err
	}
	event := releasedEvent(&claim, m.State, true)
	event["slot_lost"], event["reason"] = true, told.String()
	if err := s.store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, now, "workspace.released", event)); err != nil {
		warnings = append(warnings, "could not append workspace.released event: "+err.Error())
	}
	if s.slotLost != nil {
		s.slotLost(ctx, m, told)
	}
	return m, append([]string{told.String()}, warnings...), true, nil
}

// describeLost reads what the store has of a lost slot.
func (s *Service) describeLost(ctx context.Context, m model.Manifest, told *SlotLost) error {
	slot, err := s.cloneSlotOf(m)
	if err != nil {
		return err
	}
	last, err := slot.LatestExport(ctx)
	if err != nil || last.Head == "" {
		return err
	}
	if len(last.Changes) > 0 {
		told.Snapshot, told.Changes = last.Snapshot, last.Changes
	}
	g, store := slot.git(), slot.store()
	branch, err := g.StoreRef(ctx, store, "refs/heads/"+told.Branch)
	if err != nil || branch == last.Head {
		return err
	}
	if branch != "" {
		if contained, err := g.IsAncestor(ctx, store, last.Head, branch); err != nil || contained {
			return err
		}
	}
	told.Unmerged = last.Head
	return nil
}
