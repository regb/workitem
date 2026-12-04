package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/regb/workitem/internal/model"
	"os"
	"runtime"
)

func (s *Service) placementProfile(ctx context.Context, m model.Manifest) (model.PlacementProfile, error) {
	// A live claim uses its pinned settings even when its profile was removed.
	if c := m.Checkout.Claim; c != nil && c.Placement != nil {
		p := c.Placement
		if p.Driver != "host" {
			return model.PlacementProfile{}, fmt.Errorf("slot driver %q is not supported", p.Driver)
		}
		return model.PlacementProfile{Name: p.Profile, Driver: p.Driver, CheckoutMode: p.CheckoutMode, Isolation: p.Isolation, Reuse: p.Reuse, PassEnvironment: p.PassEnvironment}, nil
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
	if profile.Driver != "host" || profile.CheckoutMode != "worktree" || profile.Isolation != "none" || profile.Reuse != "slot" {
		return profile, fmt.Errorf("placement profile %q is not supported by the host driver", profile.Name)
	}
	return profile, nil
}
func pinHostPlacement(c *model.WorkspaceClaim, p model.PlacementProfile) {
	config, _ := json.Marshal(p.Config)
	c.HostPath = c.Path
	c.Placement = &model.Placement{Profile: p.Name, Driver: p.Driver, Kind: "host", Isolation: p.Isolation, CheckoutMode: p.CheckoutMode, Reuse: p.Reuse, Config: config, PassEnvironment: append([]string(nil), p.PassEnvironment...), DriverPath: os.Getenv("PATH"), SlotID: c.Slot, State: "ready", OS: runtime.GOOS, Arch: runtime.GOARCH}
}
