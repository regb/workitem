package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"runtime"
	"strings"
	"sync"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

func (s *Service) placementProfile(ctx context.Context, m model.Manifest) (model.PlacementProfile, error) {
	if c := m.Checkout.Claim; c != nil && c.Placement != nil {
		p := c.Placement
		profile := model.PlacementProfile{Name: p.Profile, Driver: p.Driver, CheckoutMode: p.CheckoutMode, Isolation: p.Isolation, PassEnvironment: p.PassEnvironment, Environment: maps.Clone(p.Environment), EnvironmentSecrets: maps.Clone(p.EnvironmentSecrets), OrphanTimeoutSeconds: p.OrphanTimeoutSeconds}
		if len(p.Config) > 0 {
			if err := json.Unmarshal(p.Config, &profile.Config); err != nil {
				return profile, err
			}
		}
		return profile, nil
	}
	profiles := model.PlacementProfiles{}
	if s.loadPlacementProfiles != nil {
		var err error
		profiles, err = s.loadPlacementProfiles(ctx)
		if err != nil {
			return model.PlacementProfile{}, err
		}
	}
	profile, ok := profiles.Find(m.PlacementProfileName())
	if !ok {
		return profile, fmt.Errorf("placement profile %q not found", m.PlacementProfileName())
	}
	if s.registry == nil {
		if profile.Driver != "host" || profile.CheckoutMode != "worktree" || profile.Isolation != "none" {
			return profile, fmt.Errorf("placement registry is not configured")
		}
	} else if _, _, err := s.registry.Profile(ctx, profile); err != nil {
		return profile, err
	}
	return profile, nil
}

// pinPlacement pins the profile on the new claim and reserves its driver
// slot: a warm one of its pool when the driver's slots are reusable and the item
// does not ask for a fresh slot, else a new one. held counts the profile's
// slots other items' claims hold. It returns the warm slots the claim
// retires, already marked as being collected, for the caller to destroy
// once it has saved the claim and released its locks.
func (s *Service) pinPlacement(ctx context.Context, m *model.Manifest, profile model.PlacementProfile, held int) (retiredSlots, error) {
	c := m.Checkout.Claim
	config, err := json.Marshal(profile.Config)
	if err != nil {
		return retiredSlots{}, err
	}
	path := os.Getenv("PATH")
	if s.registry != nil && s.registry.Environment != nil {
		path = s.registry.Environment["PATH"]
	}
	c.HostPath = c.Path
	c.Placement = &model.Placement{Profile: profile.Name, Driver: profile.Driver, Isolation: profile.Isolation, DriverIsolation: "none", CheckoutMode: profile.CheckoutMode, Config: config, PassEnvironment: append([]string(nil), profile.PassEnvironment...), Environment: maps.Clone(profile.Environment), EnvironmentSecrets: maps.Clone(profile.EnvironmentSecrets), OrphanTimeoutSeconds: profile.OrphanTimeoutSeconds, DriverPath: path, SlotID: c.Slot, State: "ready", OS: runtime.GOOS, Arch: runtime.GOARCH, ClaimID: c.ID}
	if profile.Driver == "host" {
		return retiredSlots{}, nil
	}
	backend, description, err := s.registry.Profile(ctx, profile)
	if err != nil {
		return retiredSlots{}, err
	}
	p := c.Placement
	p.DriverIsolation = description.Capabilities.Isolation
	p.Transport = model.TransportDirect
	if !description.Capabilities.Sockets {
		p.Transport = model.TransportRelayed
	}
	p.DriverCommand = backend.Command
	p.State = "creating"
	// A new slot is named by its claim. A forced release may have left the
	// previous resource alive for collection.
	p.SlotID = "wi-" + strings.ToLower(c.ID)
	// A driver whose slots cannot be reused keeps none warm: each claim makes
	// a new slot without pool labels, which its release destroys, and the
	// pool limit counts only claimed ones.
	if !description.Capabilities.Reusable() {
		if profile.PoolLimit > 0 && held >= profile.PoolLimit {
			return retiredSlots{}, poolLimitError(profile)
		}
		return retiredSlots{}, nil
	}
	environment := ""
	if s.slotEnvironment != nil {
		if environment, err = s.slotEnvironment(ctx, *m); err != nil {
			return retiredSlots{}, err
		}
	}
	mounts, err := s.createMounts(ctx, *m, backend)
	if err != nil {
		return retiredSlots{}, err
	}
	labels := poolLabels(c.RepositoryKey, p, environment, mounts)
	// A fresh slot is made for this item alone: it carries no pool labels,
	// so no other claim takes it, and its release destroys it.
	fresh := m.Checkout.Specification.FreshSlot
	want := ""
	if !fresh {
		p.Labels = labels
		// A worktree's driver slot follows its worktree and its pool.
		if p.CheckoutMode != "clone" {
			sum := sha256.Sum256([]byte(c.RepositoryKey + "\x00" + profile.Name + "\x00" + c.Slot + "\x00" + p.Labels[labelPool]))
			p.SlotID = "wi-" + hex.EncodeToString(sum[:12])
			want = p.SlotID
		}
	}
	choice, err := s.chooseWarmSlot(ctx, *m, profile, backend, labels, want, held, !fresh)
	if err != nil {
		return retiredSlots{}, err
	}
	if choice.chosen != nil {
		p.SlotID, p.Handle, p.Reused = choice.chosen.SlotID, choice.chosen.Handle, true
	}
	retired := retiredSlots{backend: backend, slots: choice.retire}
	for _, slot := range choice.retire {
		retired.done = append(retired.done, BeginCollect(slot.SlotID))
	}
	return retired, nil
}

func poolLimitError(profile model.PlacementProfile) error {
	return fmt.Errorf("placement profile %q already holds its pool limit of %d slots; close or shelve an item placed with it, or raise the limit", profile.Name, profile.PoolLimit)
}

// retiredSlots are warm slots a claim destroys once saved.
type retiredSlots struct {
	backend *placement.Backend
	slots   []slotprotocol.Slot
	done    []func()
}

// destroy destroys them, or, when the claim was not saved, only unmarks them.
func (r retiredSlots) destroy(ctx context.Context, s *Service, saved bool) []string {
	if !saved || r.backend == nil {
		for _, done := range r.done {
			done()
		}
		return nil
	}
	return s.retireSlots(ctx, r.backend, r.slots, r.done)
}

// createMounts are the host paths a claim's driver slot mounts: its worktree
// and the store for a shared worktree, none for a clone, and for a relayed
// slot whose driver mounts host paths, those its item's agent shares.
func (s *Service) createMounts(ctx context.Context, m model.Manifest, backend *placement.Backend) ([]slotprotocol.Mount, error) {
	c := m.Checkout.Claim
	p := c.Placement
	// A clone shares no files with the host: nothing is mounted.
	mounts := []slotprotocol.Mount{{Path: c.HostPath}, {Path: m.Repository.OperationalRoot()}}
	if p.CheckoutMode == "clone" {
		mounts = nil
	}
	// A relayed slot shares no files with the host but the ones mounted at
	// its creation: the ones its item's agent shares with others, such as
	// its account's login, when its driver mounts host paths.
	if p.Relayed() && s.slotMounts != nil {
		description, err := backend.Describe(ctx)
		if err != nil {
			return nil, err
		}
		if description.Capabilities.Mount {
			extra, err := s.slotMounts(ctx, m)
			if err != nil {
				return nil, err
			}
			mounts = append(mounts, extra...)
		}
	}
	return mounts, nil
}

// poolLocks serializes the claims of each pool-limited profile, by name.
var poolLocks sync.Map

// holdPoolLimit takes a pool-limited profile's lock and refuses a claim
// beyond its limit: the slots its claims hold, in every repository, other
// than the item's own. The caller releases the lock once the claim is saved
// or refused.
func (s *Service) holdPoolLimit(m model.Manifest, profile model.PlacementProfile) (func(), int, error) {
	if profile.PoolLimit <= 0 || profile.Driver == "host" {
		return func() {}, 0, nil
	}
	value, _ := poolLocks.LoadOrStore(profile.Name, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	items, errs := s.store.ListManifests()
	if len(errs) > 0 {
		lock.Unlock()
		return nil, 0, errs[0]
	}
	held := 0
	for _, item := range items {
		if item.ID == m.ID {
			continue
		}
		if c := item.Checkout.Claim; c != nil && c.Placement != nil && c.Placement.Profile == profile.Name && c.Placement.Driver != "host" {
			held++
		}
	}
	// Warm slots count too: pinPlacement decides, knowing the driver.
	return lock.Unlock, held, nil
}

// ensurePlacement persists its reservation before create. A failed create is
// retryable by the same slot identity and uses only the claim's pinned
// settings. A reserved warm slot is taken (see takeWarmSlot); one that cannot
// be is destroyed, and the claim reserves a fresh slot instead, which a
// warning reports.
func (s *Service) ensurePlacement(ctx context.Context, m model.Manifest) (model.Manifest, []string, error) {
	c := m.Checkout.Claim
	if c == nil || c.Placement == nil || c.Placement.Driver == "host" {
		return m, nil, nil
	}
	if s.registry == nil {
		return m, nil, fmt.Errorf("placement registry is not configured")
	}
	p := c.Placement
	if p.State == "destroying" {
		return m, nil, fmt.Errorf("slot %s is being destroyed; retry release before claiming it again", p.SlotID)
	}
	backend, err := s.registry.Driver(p.Driver, p.Config, p.DriverCommand, p.DriverPath)
	if err != nil {
		return m, nil, err
	}
	if p.State == "ready" && len(p.Handle) > 0 {
		return m, nil, nil
	}
	if err := s.store.SaveManifest(ctx, m); err != nil {
		return m, nil, err
	}
	mounts, err := s.createMounts(ctx, m, backend)
	if err != nil {
		return m, nil, fmt.Errorf("create slot %s: %w", p.SlotID, err)
	}
	labels := maps.Clone(p.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[slotprotocol.LabelRepository] = repositoryKey(m.Repository)
	request := slotprotocol.CreateRequest{SlotID: p.SlotID, Owner: s.registry.Owner, Mounts: mounts, Labels: labels}
	var warnings []string
	var placed slotprotocol.Slot
	taken := false
	if p.Reused {
		var reason string
		placed, taken, reason, err = s.takeWarmSlot(ctx, m, backend, request)
		if err != nil {
			return m, nil, fmt.Errorf("take warm slot %s: %w", p.SlotID, err)
		}
		if !taken {
			warnings = append(warnings, fmt.Sprintf("warm slot %s %s; destroyed it and made a fresh slot", p.SlotID, reason))
			// A worktree's driver slot keeps its ID, which the destroy
			// freed; a clone's fresh slot is named by its claim.
			if p.CheckoutMode == "clone" {
				p.SlotID = "wi-" + strings.ToLower(c.ID)
			}
			p.Reused, p.Handle = false, nil
			request.SlotID = p.SlotID
			if err := s.store.SaveManifest(ctx, m); err != nil {
				return m, warnings, err
			}
		}
	}
	if !taken {
		placed, err = backend.Create(ctx, request)
		if err != nil {
			return m, warnings, fmt.Errorf("create slot %s: %w", p.SlotID, err)
		}
	}
	// A relayed slot runs wi's build of its platform; a direct one runs
	// this host's executables. The platform names a host file: only wi's
	// own are accepted, whatever the driver reports.
	if err := placed.Platform.Validate(); err != nil {
		return m, warnings, fmt.Errorf("create slot %s: %w", p.SlotID, err)
	}
	if !p.Relayed() && (placed.Platform.OS != runtime.GOOS || placed.Platform.Arch != runtime.GOARCH) {
		return m, warnings, fmt.Errorf("a direct host slot must run on this host's platform")
	}
	p.Handle, p.Root, p.Address, p.OS, p.Arch, p.State = placed.Handle, placed.Root, placed.Address, placed.Platform.OS, placed.Platform.Arch, "ready"
	if p.CheckoutMode == "clone" {
		// The checkout is the clone inside the slot. It has no host path,
		// even when this driver's root happens to be on the host's disk.
		c.Path, c.HostPath = clonePath(placed.Root), ""
	}
	if err := s.store.SaveManifest(ctx, m); err != nil {
		return m, warnings, err
	}
	return m, warnings, nil
}

// PlacementReleaseError means the checkout was releasable, but its driver
// resource could not be removed. Forced close may clear the claim and leave it
// for collection without treating dirty work as releasable.
type PlacementReleaseError struct{ Err error }

func (e *PlacementReleaseError) Error() string { return "destroy placement: " + e.Err.Error() }
func (e *PlacementReleaseError) Unwrap() error { return e.Err }

// SlotDestroying reports a claim whose release passed its checks and began
// destroying the driver's slot. Its slot no longer runs commands.
func SlotDestroying(m model.Manifest) bool {
	c := m.Checkout.Claim
	return c != nil && c.Placement != nil && c.Placement.Driver != "host" && c.Placement.State == "destroying"
}

// releasePlacement parks a driver slot of a pool for the next claim, or
// destroys it: when destroy is asked, when the item asked for a fresh slot,
// or when the slot belongs to no pool (its driver's slots are not
// reusable, or the claim was made before slots were pooled).
func (s *Service) releasePlacement(ctx context.Context, m model.Manifest, destroy bool) ([]string, error) {
	c := m.Checkout.Claim
	if c == nil || c.Placement == nil || c.Placement.Driver == "host" {
		return nil, nil
	}
	if s.registry == nil {
		return nil, fmt.Errorf("placement registry is not configured")
	}
	if !destroy && Pooled(m) && c.Placement.State == "ready" {
		return s.parkPlacement(ctx, m)
	}
	return nil, s.destroyPlacement(ctx, m)
}

// Pooled reports a claim whose driver slot is kept warm at release: one
// made with pool labels, for an item that did not ask for a fresh slot.
func Pooled(m model.Manifest) bool {
	c := m.Checkout.Claim
	return c != nil && c.Placement != nil && c.Placement.Labels[labelPool] != "" && !m.Checkout.Specification.FreshSlot
}

func (s *Service) destroyPlacement(ctx context.Context, m model.Manifest) error {
	c := m.Checkout.Claim
	if c == nil || c.Placement == nil || c.Placement.Driver == "host" {
		return nil
	}
	if s.registry == nil {
		return fmt.Errorf("placement registry is not configured")
	}
	p := c.Placement
	if p.State != "destroying" {
		p.State = "destroying"
		if err := s.store.SaveManifest(ctx, m); err != nil {
			return err
		}
	}
	backend, err := s.registry.Driver(p.Driver, p.Config, p.DriverCommand, p.DriverPath)
	if err != nil {
		return err
	}
	handle := p.Handle
	if len(handle) == 0 {
		// An interrupted create may have succeeded without publishing its handle.
		slots, err := backend.List(ctx, s.registry.Owner)
		if err != nil {
			return err
		}
		for _, slot := range slots {
			if slot.SlotID == p.SlotID {
				handle = slot.Handle
				break
			}
		}
		if len(handle) == 0 {
			return nil
		}
	}
	return backend.Destroy(ctx, handle)
}
