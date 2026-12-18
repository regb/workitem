package workspace

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// A profile keeps at most its warm limit of released slots warm for each
// repository (model.PlacementProfile.WarmSlots). A release decides: when the
// slots already warm reach the limit, its slot is destroyed rather than
// parked. Worktrees count per repository, whatever profile released them,
// since every worktree profile of a repository shares them; the releasing
// claim's profile sets the limit.
//
// Releases of one profile and repository decide one at a time, under
// warmLocks. A slot a release keeps is still named by its item's claim
// until the item is saved, after the decision: parked remembers it, by slot
// and claim, so that the next release counts it as warm.
var (
	warmLocks sync.Map
	parked    sync.Map
)

func lockWarm(key string) func() {
	value, _ := warmLocks.LoadOrStore(key, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

// warmLimit reads the limit of the profile a claim was made with, as the
// profile is now; a profile since removed keeps the default.
func (s *Service) warmLimit(ctx context.Context, name string) (int, error) {
	profiles := model.PlacementProfiles{}
	if s.loadPlacementProfiles != nil {
		var err error
		if profiles, err = s.loadPlacementProfiles(ctx); err != nil {
			return 0, err
		}
	}
	if profile, ok := profiles.Find(name); ok {
		return profile.WarmSlots(), nil
	}
	return model.DefaultWarmLimit, nil
}

// warmDecision is a release's decision to keep its slot warm or not. keep
// records a kept slot as warm; the caller calls done once it has parked it
// (or failed to).
type warmDecision struct {
	keep   bool
	reason string
	done   func()
}

// claimedSlots are the slots and worktrees items' claims name, other than
// those whose release kept them warm. It forgets kept slots no claim names
// any longer: their items were saved, and they count as warm unnamed.
func (s *Service) claimedSlots(exclude string) (map[string]bool, error) {
	remembered := map[any]any{}
	parked.Range(func(key, value any) bool { remembered[key] = value; return true })
	items, errs := s.store.ListManifests()
	if len(errs) > 0 {
		return nil, errs[0]
	}
	claimed := map[string]bool{}
	named := map[any]bool{}
	name := func(key, claim string) {
		if released, ok := remembered[key]; ok && released == claim {
			named[key] = true
			return
		}
		claimed[key] = true
	}
	for _, item := range items {
		c := item.Checkout.Claim
		if item.ID == exclude || c == nil {
			continue
		}
		if p := c.Placement; p != nil && p.SlotID != "" && p.Driver != "host" {
			name(p.SlotID, c.ID)
		}
		if c.Path != "" && (c.Placement == nil || c.Placement.CheckoutMode != "clone") {
			if path, err := filepath.Abs(c.Path); err == nil {
				name(path, c.ID)
			}
		}
	}
	for key, value := range remembered {
		if !named[key] {
			parked.CompareAndDelete(key, value)
		}
	}
	return claimed, nil
}

// decideWarmWorktree decides whether a released worktree stays warm. The
// caller releases the decision's lock with done.
func (s *Service) decideWarmWorktree(ctx context.Context, m model.Manifest) (warmDecision, error) {
	c := m.Checkout.Claim
	limit, err := s.warmLimit(ctx, m.PlacementProfileName())
	if err != nil {
		return warmDecision{}, err
	}
	repository := repositoryKey(m.Repository)
	unlock := lockWarm("worktree\x00" + repository)
	slots, _, err := listSlots(filepath.Join(s.store.WorktreesDir(), repository))
	if err != nil {
		unlock()
		return warmDecision{}, err
	}
	claimed, err := s.claimedSlots(m.ID)
	if err != nil {
		unlock()
		return warmDecision{}, err
	}
	own, _ := filepath.Abs(c.Path)
	warm := 0
	for _, slot := range slots {
		if path, err := filepath.Abs(slot.Path); err == nil && path != own && !claimed[path] {
			warm++
		}
	}
	if warm >= limit {
		return warmDecision{reason: warmLimitReason(c.Slot, m.PlacementProfileName(), limit), done: unlock}, nil
	}
	return warmDecision{keep: true, done: func() {
		parked.Store(own, c.ID)
		unlock()
	}}, nil
}

// decideWarmSlot decides whether a released pooled driver slot stays warm.
func (s *Service) decideWarmSlot(ctx context.Context, m model.Manifest, backend *placement.Backend) (warmDecision, error) {
	c := m.Checkout.Claim
	p := c.Placement
	limit, err := s.warmLimit(ctx, p.Profile)
	if err != nil {
		return warmDecision{}, err
	}
	repository := repositoryKey(m.Repository)
	unlock := lockWarm("slot\x00" + p.Profile + "\x00" + repository)
	listed, err := backend.List(ctx, s.registry.Owner)
	if err != nil {
		unlock()
		return warmDecision{}, fmt.Errorf("list %s slots: %w", backend.Name(), err)
	}
	claimed, err := s.claimedSlots(m.ID)
	if err != nil {
		unlock()
		return warmDecision{}, err
	}
	warm := 0
	for _, slot := range listed {
		if slot.SlotID == "" || slot.SlotID == p.SlotID || claimed[slot.SlotID] || slot.Labels[slotprotocol.LabelOwner] != s.registry.Owner || slot.Labels[labelPool] == "" || slot.Labels[labelProfile] != p.Profile || slot.Labels[slotprotocol.LabelRepository] != repository {
			continue
		}
		if _, busy := collecting.Load(slot.SlotID); busy {
			continue
		}
		warm++
	}
	if warm >= limit {
		return warmDecision{reason: warmLimitReason(p.SlotID, p.Profile, limit), done: unlock}, nil
	}
	return warmDecision{keep: true, done: func() {
		parked.Store(p.SlotID, c.ID)
		unlock()
	}}, nil
}

func warmLimitReason(slot, profile string, limit int) string {
	if limit == 0 {
		return fmt.Sprintf("destroyed slot %s rather than keep it warm: placement profile %q keeps no warm slots", slot, profile)
	}
	return fmt.Sprintf("destroyed slot %s rather than keep it warm: placement profile %q already keeps its warm limit of %d for this repository", slot, profile, limit)
}
