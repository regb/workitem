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
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

func (s *Service) placementProfile(ctx context.Context, m model.Manifest) (model.PlacementProfile, error) {
	if c := m.Checkout.Claim; c != nil && c.Placement != nil {
		p := c.Placement
		profile := model.PlacementProfile{Name: p.Profile, Driver: p.Driver, CheckoutMode: p.CheckoutMode, Isolation: p.Isolation, Reuse: p.Reuse, PassEnvironment: p.PassEnvironment, Environment: maps.Clone(p.Environment), EnvironmentSecrets: maps.Clone(p.EnvironmentSecrets)}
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
		if profile.Driver != "host" || profile.CheckoutMode != "worktree" || profile.Isolation != "none" || profile.Reuse != "slot" {
			return profile, fmt.Errorf("placement registry is not configured")
		}
	} else if _, _, err := s.registry.Profile(ctx, profile); err != nil {
		return profile, err
	}
	return profile, nil
}
func (s *Service) pinPlacement(ctx context.Context, m *model.Manifest, profile model.PlacementProfile) error {
	c := m.Checkout.Claim
	config, err := json.Marshal(profile.Config)
	if err != nil {
		return err
	}
	path := os.Getenv("PATH")
	if s.registry != nil && s.registry.Environment != nil {
		path = s.registry.Environment["PATH"]
	}
	c.HostPath = c.Path
	c.Placement = &model.Placement{Profile: profile.Name, Driver: profile.Driver, Kind: "host", Isolation: profile.Isolation, CheckoutMode: profile.CheckoutMode, Reuse: profile.Reuse, Config: config, PassEnvironment: append([]string(nil), profile.PassEnvironment...), Environment: maps.Clone(profile.Environment), EnvironmentSecrets: maps.Clone(profile.EnvironmentSecrets), DriverPath: path, SlotID: c.Slot, State: "ready", OS: runtime.GOOS, Arch: runtime.GOARCH}
	if profile.Driver == "host" {
		return nil
	}
	backend, description, err := s.registry.Profile(ctx, profile)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(c.RepositoryKey + "\x00" + profile.Name + "\x00" + c.Slot))
	c.Placement.SlotID = "wi-" + hex.EncodeToString(sum[:12])
	// No-reuse placements reserve a fresh resource for each claim. A forced
	// release may have left the previous resource alive for collection.
	if profile.Reuse == "none" {
		c.Placement.SlotID = "wi-" + strings.ToLower(c.ID)
	}
	c.Placement.Kind = description.Kind
	c.Placement.Transport = model.TransportDirect
	if !description.Capabilities.Sockets {
		c.Placement.Transport = model.TransportRelayed
	}
	c.Placement.DriverCommand = backend.Command
	c.Placement.State = "creating"
	return nil
}

// poolLocks serializes the claims of each pool-limited profile, by name.
var poolLocks sync.Map

// holdPoolLimit takes a pool-limited profile's lock and refuses a claim
// beyond its limit: the slots its claims hold, in every repository, other
// than the item's own. The caller releases the lock once the claim is saved
// or refused.
func (s *Service) holdPoolLimit(m model.Manifest, profile model.PlacementProfile) (func(), error) {
	if profile.PoolLimit <= 0 || profile.Driver == "host" {
		return func() {}, nil
	}
	value, _ := poolLocks.LoadOrStore(profile.Name, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	items, errs := s.store.ListManifests()
	if len(errs) > 0 {
		lock.Unlock()
		return nil, errs[0]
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
	if held >= profile.PoolLimit {
		lock.Unlock()
		return nil, fmt.Errorf("placement profile %q already holds its pool limit of %d slots; close or shelve an item placed with it, or raise the limit", profile.Name, profile.PoolLimit)
	}
	return lock.Unlock, nil
}

// ensurePlacement persists its reservation before create. A failed create is
// retryable by the same slot identity and uses only the claim's pinned settings.
func (s *Service) ensurePlacement(ctx context.Context, m model.Manifest) (model.Manifest, error) {
	c := m.Checkout.Claim
	if c == nil || c.Placement == nil || c.Placement.Driver == "host" {
		return m, nil
	}
	if s.registry == nil {
		return m, fmt.Errorf("placement registry is not configured")
	}
	p := c.Placement
	if p.State == "destroying" {
		return m, fmt.Errorf("slot %s is being destroyed; retry release before claiming it again", p.SlotID)
	}
	backend, err := s.registry.Driver(p.Driver, p.Config, p.DriverCommand, p.DriverPath)
	if err != nil {
		return m, err
	}
	if p.State == "ready" && len(p.Handle) > 0 {
		return m, nil
	}
	if err := s.store.SaveManifest(ctx, m); err != nil {
		return m, err
	}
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
			return m, fmt.Errorf("create slot %s: %w", p.SlotID, err)
		}
		if description.Capabilities.Mount {
			extra, err := s.slotMounts(ctx, m)
			if err != nil {
				return m, fmt.Errorf("create slot %s: %w", p.SlotID, err)
			}
			mounts = append(mounts, extra...)
		}
	}
	placed, err := backend.Create(ctx, slotprotocol.CreateRequest{SlotID: p.SlotID, Owner: s.registry.Owner, Mounts: mounts, Labels: map[string]string{slotprotocol.LabelRepository: repositoryKey(m.Repository)}})
	if err != nil {
		return m, fmt.Errorf("create slot %s: %w", p.SlotID, err)
	}
	// A relayed slot runs wi's build of its platform; a direct one runs
	// this host's executables. The platform names a host file: only wi's
	// own are accepted, whatever the driver reports.
	if err := placed.Platform.Validate(); err != nil {
		return m, fmt.Errorf("create slot %s: %w", p.SlotID, err)
	}
	if !p.Relayed() && (placed.Platform.OS != runtime.GOOS || placed.Platform.Arch != runtime.GOARCH) {
		return m, fmt.Errorf("a direct host slot must run on this host's platform")
	}
	p.Handle, p.Root, p.OS, p.Arch, p.State = placed.Handle, placed.Root, placed.Platform.OS, placed.Platform.Arch, "ready"
	if p.CheckoutMode == "clone" {
		// The checkout is the clone inside the slot. It has no host path,
		// even when this driver's root happens to be on the host's disk.
		c.Path, c.HostPath = clonePath(placed.Root), ""
	}
	if err := s.store.SaveManifest(ctx, m); err != nil {
		return m, err
	}
	return m, nil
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
