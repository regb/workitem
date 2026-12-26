package daemonapi_test

import (
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/proto"
)

func TestStartSelectsPlacementBeforeClaim(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "start-placement")
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "development", Driver: "host"}})
	item := newItem(t, f, repo, "select on start")
	started := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item.Id, Start: &v1.StartOptions{PlacementProfile: "development", Mode: v1.AgentMode_AGENT_MODE_HEADLESS, SendNothing: true}})
	apitest.Wait(t, f.Clients, started.Job)
	got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item
	if got.Checkout.Executor != "development" || got.Checkout.Claim.GetPlacement().GetProfile() != "development" {
		t.Fatal(got)
	}
}

func TestPlacementProfilesAndClaims(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "placements")
	initial := call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{})
	if len(initial.Profiles) != 1 || initial.Profiles[0].Name != "local" || initial.Profiles[0].Driver != "host" {
		t.Fatal(initial)
	}
	drivers := call(t, f.Clients.Placements.ListSlotDrivers, &v1.ListSlotDriversRequest{})
	// The host driver, then the process sandbox built in for this platform
	// and the container drivers, when their tools are present.
	if len(drivers.Drivers) == 0 || drivers.Drivers[0].Name != "host" {
		t.Fatal(drivers)
	}
	builtIn := map[string]string{"seatbelt": "process", "bwrap": "process", "docker": "container", "apple": "vm", "ssh": "none", "kubernetes": "container"}
	for _, d := range drivers.Drivers[1:] {
		if want, ok := builtIn[d.Name]; !ok || d.Isolation != want {
			t.Fatal(drivers)
		}
	}
	p := &v1.PlacementProfile{Name: "development", Driver: "host"}
	added := call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: p, ExpectedRevision: proto.Uint64(initial.Revision)})
	refused(t, connect.CodeAborted, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: p, ExpectedRevision: proto.Uint64(initial.Revision)})
	current := call(t, f.Clients.Placements.GetRepositoryPlacement, &v1.GetRepositoryPlacementRequest{RepositoryId: repo})
	if current.Profile != "" {
		t.Fatal(current)
	}
	call(t, f.Clients.Placements.SetRepositoryPlacement, &v1.SetRepositoryPlacementRequest{RepositoryId: repo, Profile: p.Name, ExpectedRevision: proto.Uint64(added.Revision)})
	item := newItem(t, f, repo, "repository default")
	if item.Checkout.Executor != p.Name {
		t.Fatal(item)
	}
	local := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "explicit local", PlacementProfile: "local"}).Item
	if local.Checkout.Executor != "local" {
		t.Fatal(local)
	}
	refused(t, connect.CodeNotFound, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "bad profile", PlacementProfile: "missing"})
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	claim := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	if claim.Placement.GetProfile() != p.Name || claim.Placement.GetDriver() != "host" || claim.Placement.GetIsolation() != "none" || claim.HostPath != claim.Path || claim.Placement.GetSlotId() != claim.Slot {
		t.Fatal(claim)
	}
	// The installation's default is for repositories without their own.
	call(t, f.Clients.Placements.SetRepositoryPlacement, &v1.SetRepositoryPlacementRequest{RepositoryId: repo})
	call(t, f.Clients.Placements.SetDefaultPlacement, &v1.SetDefaultPlacementRequest{Profile: p.Name})
	defaulted := newItem(t, f, repo, "installation default")
	if defaulted.Checkout.Executor != p.Name {
		t.Fatal(defaulted)
	}
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: defaulted.Id, State: v1.ItemState_ITEM_STATE_CLOSED, Resolution: v1.Resolution_RESOLUTION_ABANDONED})
	if got := call(t, f.Clients.Placements.GetRepositoryPlacement, &v1.GetRepositoryPlacementRequest{RepositoryId: repo}); got.Profile != "" || got.EffectiveProfile != p.Name {
		t.Fatal(got)
	}
	call(t, f.Clients.Placements.SetRepositoryPlacement, &v1.SetRepositoryPlacementRequest{RepositoryId: repo, Profile: "local"})
	if got := newItem(t, f, repo, "repository says local"); got.Checkout.Executor != "local" {
		t.Fatal(got)
	}
	refused(t, connect.CodeNotFound, f.Clients.Placements.SetDefaultPlacement, &v1.SetDefaultPlacementRequest{Profile: "missing"})
	call(t, f.Clients.Placements.SetDefaultPlacement, &v1.SetDefaultPlacementRequest{})
	// Editing or deleting the profile does not mutate an existing placement.
	p.Label = "changed"
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: p})
	call(t, f.Clients.Placements.SetRepositoryPlacement, &v1.SetRepositoryPlacementRequest{RepositoryId: repo})
	call(t, f.Clients.Placements.DeletePlacementProfile, &v1.DeletePlacementProfileRequest{Name: p.Name})
	again := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	if !proto.Equal(claim, again) {
		t.Fatalf("claim changed: %v -> %v", claim, again)
	}
	refused(t, connect.CodeFailedPrecondition, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item.Id, Start: &v1.StartOptions{PlacementProfile: "local"}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "local", Driver: "host"}})
}

// Synthetic records exercise future enforcing drivers without launching one.
func TestPlacementIsolationLadder(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "placement-isolation")
	for _, isolation := range []string{"process", "container", "vm"} {
		p := model.PlacementProfile{Name: isolation, Driver: "synthetic", CheckoutMode: "clone", Isolation: isolation}
		if _, err := f.Core().Database().ChangePlacementProfile(coordinator.ChangePlacementProfileCommand{Put: &p}); err != nil {
			t.Fatal(err)
		}
	}
	source := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "isolated parent", PlacementProfile: "container"}).Item
	agent, _ := f.AgentClients(t, source.Id)
	for _, name := range []string{"local", "process", "vm"} {
		call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + source.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE, Id: name}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	}
	for _, name := range []string{"local", "process"} {
		refused(t, connect.CodePermissionDenied, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "less isolated", PlacementProfile: name})
	}
	for _, name := range []string{"container", "vm"} {
		call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "equal or more isolated", PlacementProfile: name})
	}
	local := newItem(t, f, repo, "local target")
	refused(t, connect.CodePermissionDenied, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + source.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: local.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + source.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: local.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_VIEW})
	// Ownership does not bypass isolation for writes into a less isolated child.
	m, err := f.App().Store.LoadManifest(local.Id)
	if err != nil {
		t.Fatal(err)
	}
	m.Owner = "item:" + source.Id
	if err := f.App().Store.SaveManifest(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	refused(t, connect.CodePermissionDenied, agent.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: local.Id, SkipSetup: true})
}

func TestPlacementAccessAndDelegation(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "placement-access")
	for _, name := range []string{"parent-place", "other-place"} {
		call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: name, Driver: "host"}})
	}
	parent := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "parent", PlacementProfile: "parent-place"}).Item
	agent, _ := f.AgentClients(t, parent.Id)
	visible := call(t, agent.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{})
	if len(visible.Profiles) != 1 || visible.Profiles[0].Name != "parent-place" {
		t.Fatal(visible)
	}
	child := call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "inherited"}).Item
	if child.Checkout.Executor != "parent-place" {
		t.Fatal(child)
	}
	refused(t, connect.CodePermissionDenied, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "not inherited", PlacementProfile: "other-place"})
	refused(t, connect.CodePermissionDenied, agent.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "new-place", Driver: "host"}})
	refused(t, connect.CodePermissionDenied, agent.Placements.DeletePlacementProfile, &v1.DeletePlacementProfileRequest{Name: "parent-place"})
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + parent.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE, Id: "other-place"}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	other := call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "granted", PlacementProfile: "other-place"}).Item
	if other.Checkout.Executor != "other-place" {
		t.Fatal(other)
	}
	// Manage is a profile-specific permission, not person-only.
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + parent.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE, Id: "other-place"}, Level: v1.AccessLevel_ACCESS_LEVEL_MANAGE})
	call(t, agent.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "other-place", Driver: "host", Label: "managed by agent"}})
	// An item that has not claimed a workspace yet would fail to start
	// without its profile: removal names it instead.
	_, err := agent.Placements.DeletePlacementProfile(t.Context(), connect.NewRequest(&v1.DeletePlacementProfileRequest{Name: "other-place"}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), other.Id) {
		t.Fatalf("removing a profile an unclaimed item names: %v", err)
	}
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: other.Id, Resolution: v1.Resolution_RESOLUTION_ABANDONED}).Job)
	call(t, agent.Placements.DeletePlacementProfile, &v1.DeletePlacementProfileRequest{Name: "other-place"})
}
