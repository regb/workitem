package daemonapi_test

import (
	"path/filepath"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

// A profile keeps released slots warm up to its warm limit for each
// repository; a release beyond it destroys its slot. The limit is part of
// the profile: unset by default, and listed as set.
func TestReleaseBeyondTheWarmLimitDestroysTheSlot(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "warm-limit")
	settings, _ := structpb.NewStruct(map[string]any{"dir": f.slots})
	one := uint32(1)
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "warm", Driver: "directory", CheckoutMode: "clone", Config: settings, WarmLimit: &one}})
	for _, p := range call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{}).Profiles {
		if p.Name == "warm" && p.GetWarmLimit() != 1 {
			t.Fatalf("listed warm limit = %v", p.WarmLimit)
		}
		if p.Name == "local" && p.WarmLimit != nil {
			t.Fatalf("local lists a warm limit: %v", p.GetWarmLimit())
		}
	}
	first, firstClaim := f.startOn(t, "warm", "first", "")
	second, secondClaim := f.startOn(t, "warm", "second", "")
	firstRoot, secondRoot := filepath.Dir(firstClaim.Path), filepath.Dir(secondClaim.Path)
	if firstRoot == secondRoot {
		t.Fatal("two items share a slot")
	}
	f.release(t, first.Id)
	if !exists(filepath.Join(firstRoot, ".wi-released")) {
		t.Fatal("the release within the warm limit did not keep its slot")
	}
	released := call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: second.Id})
	if exists(secondRoot) {
		t.Fatal("the release beyond the warm limit kept its slot")
	}
	if !exists(firstRoot) {
		t.Fatal("the warm slot went too")
	}
	found := false
	for _, w := range released.Warnings {
		found = found || w == "destroyed slot "+secondClaim.GetPlacement().GetSlotId()+" rather than keep it warm: placement profile \"warm\" already keeps its warm limit of 1 for this repository"
	}
	if !found {
		t.Fatalf("warnings = %q", released.Warnings)
	}
}
