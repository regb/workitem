package cli

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
)

type placementAccessClient struct {
	corev1connect.ItemServiceClient
	target *v1.AccessTarget
}

func (c *placementAccessClient) GrantAccess(_ context.Context, r *connect.Request[v1.GrantAccessRequest]) (*connect.Response[v1.GrantAccessResponse], error) {
	c.target = r.Msg.Target
	return connect.NewResponse(&v1.GrantAccessResponse{Entry: &v1.AccessEntry{Subject: r.Msg.Subject, Target: r.Msg.Target, Level: r.Msg.Level}}), nil
}
func TestPlacementAccessTarget(t *testing.T) {
	f := newClientFixture(t)
	c := &placementAccessClient{ItemServiceClient: f.cfg.API.Items}
	f.cfg.API.Items = c
	out := f.run(t, "access", "grant", "--every-item", "--on-placement-profile", "box", "--level", "view")
	if c.target.Kind != v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE || c.target.Id != "box" || !strings.Contains(out, "placement profile box") {
		t.Fatal(c.target, out)
	}
}

type placementClient struct {
	corev1connect.PlacementProfileServiceClient
	profiles   []*v1.PlacementProfile
	put        *v1.PutPlacementProfileRequest
	deleted    *v1.DeletePlacementProfileRequest
	set        *v1.SetRepositoryPlacementRequest
	setDefault *v1.SetDefaultPlacementRequest
	doctor     *v1.CheckPlacementProfileRequest
	collected  bool
}

func (c *placementClient) ListPlacementProfiles(context.Context, *connect.Request[v1.ListPlacementProfilesRequest]) (*connect.Response[v1.ListPlacementProfilesResponse], error) {
	return connect.NewResponse(&v1.ListPlacementProfilesResponse{Profiles: c.profiles, Revision: 7}), nil
}
func (c *placementClient) PutPlacementProfile(_ context.Context, r *connect.Request[v1.PutPlacementProfileRequest]) (*connect.Response[v1.PutPlacementProfileResponse], error) {
	c.put = r.Msg
	c.profiles = []*v1.PlacementProfile{r.Msg.Profile}
	return connect.NewResponse(&v1.PutPlacementProfileResponse{Profiles: c.profiles, Revision: 8}), nil
}
func (c *placementClient) DeletePlacementProfile(_ context.Context, r *connect.Request[v1.DeletePlacementProfileRequest]) (*connect.Response[v1.DeletePlacementProfileResponse], error) {
	c.deleted = r.Msg
	return connect.NewResponse(&v1.DeletePlacementProfileResponse{Revision: 8}), nil
}
func (c *placementClient) ListSlotDrivers(context.Context, *connect.Request[v1.ListSlotDriversRequest]) (*connect.Response[v1.ListSlotDriversResponse], error) {
	return connect.NewResponse(&v1.ListSlotDriversResponse{Drivers: []*v1.SlotDriver{
		{Name: "docker", BuiltIn: true, Isolation: "container", Tty: true, Stop: true, Persistent: true},
		{Name: "hosted", Isolation: "vm", Settings: []*v1.SlotDriverSetting{
			{Name: "api_key", Type: "string", Description: "The provider's key", Required: true, Secret: true},
			{Name: "cpus", Type: "string"}, {Name: "disk", Type: "integer"}, {Name: "gpu", Type: "boolean"},
			{Name: "regions", Type: "list", Values: []string{"eu", "us"}}, {Name: "tags", Type: "map"},
		}},
		{Name: "broken", Error: "not found"},
	}}), nil
}

func TestPlacementDriverSettingsCLI(t *testing.T) {
	f := newClientFixture(t)
	c := &placementClient{}
	f.cfg.API.Placements = c
	f.run(t, "placement", "profile", "add", "far", "--driver", "hosted", "--set-secret", "api_key=hosted-key", "cpus=2", "disk=20", "gpu=true", "regions=eu, us", "tags=team=a,tier=b")
	want := map[string]any{
		"api_key": map[string]any{"$secret": "hosted-key"}, "cpus": "2", "disk": 20.0, "gpu": true,
		"regions": []any{"eu", "us"}, "tags": map[string]any{"team": "a", "tier": "b"},
	}
	if got := c.put.Profile.Config.AsMap(); !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %v, want %v", got, want)
	}
	f.run(t, "placement", "profile", "put", "far", "--driver", "hosted", `regions=["eu"]`, `tags={"a":"b"}`)
	if got := c.put.Profile.Config.AsMap(); !reflect.DeepEqual(got, map[string]any{"regions": []any{"eu"}, "tags": map[string]any{"a": "b"}}) {
		t.Fatalf("sent %v", got)
	}
	for _, setting := range [][]string{{"disk=big"}, {"disk=1.5"}, {"gpu=2"}, {"tags=loose"}, {"--set-secret", "api_key=Not/A/Name"}, {"--set-secret", "api_key"}} {
		if code := Run(t.Context(), append([]string{"placement", "profile", "put", "far", "--driver", "hosted"}, setting...), f.cfg); code != ExitUsage {
			t.Errorf("%v: %d", setting, code)
		}
	}
	list := f.run(t, "placement", "drivers")
	for _, line := range []string{"vm, says its executable", "headless, terminal", "not found"} {
		if !strings.Contains(list, line) {
			t.Errorf("%q is not in\n%s", line, list)
		}
	}
	if one := f.run(t, "placement", "drivers", "hosted"); !strings.Contains(one, "secret, required") || !strings.Contains(one, "eu, us") || strings.Contains(one, "docker") {
		t.Fatal(one)
	}
	if code := Run(t.Context(), []string{"placement", "drivers", "none"}, f.cfg); code == 0 {
		t.Fatal("an unknown driver was described")
	}
}
func (c *placementClient) GetRepositoryPlacement(context.Context, *connect.Request[v1.GetRepositoryPlacementRequest]) (*connect.Response[v1.GetRepositoryPlacementResponse], error) {
	return connect.NewResponse(&v1.GetRepositoryPlacementResponse{Profile: "local", Revision: 9}), nil
}
func (c *placementClient) SetRepositoryPlacement(_ context.Context, r *connect.Request[v1.SetRepositoryPlacementRequest]) (*connect.Response[v1.SetRepositoryPlacementResponse], error) {
	c.set = r.Msg
	return connect.NewResponse(&v1.SetRepositoryPlacementResponse{Profile: r.Msg.Profile, Revision: 10}), nil
}

func (c *placementClient) CheckPlacementProfile(_ context.Context, r *connect.Request[v1.CheckPlacementProfileRequest]) (*connect.Response[v1.CheckPlacementProfileResponse], error) {
	c.doctor = r.Msg
	return connect.NewResponse(&v1.CheckPlacementProfileResponse{}), nil
}
func (c *placementClient) CollectSlots(context.Context, *connect.Request[v1.CollectSlotsRequest]) (*connect.Response[v1.CollectSlotsResponse], error) {
	c.collected = true
	return connect.NewResponse(&v1.CollectSlotsResponse{}), nil
}
func TestPlacementMaintenanceCLI(t *testing.T) {
	f := newClientFixture(t)
	c := &placementClient{}
	f.cfg.API.Placements = c
	f.run(t, "placement", "doctor", "development", "--command", "go", "--json")
	if c.doctor.GetProfile() != "development" || len(c.doctor.Commands) != 1 || c.doctor.Commands[0] != "go" {
		t.Fatal(c.doctor)
	}
	f.run(t, "placement", "collect", "--json")
	if !c.collected {
		t.Fatal("collection not requested")
	}
	for _, args := range [][]string{{"placement", "doctor"}, {"placement", "doctor", "a", "b"}, {"placement", "collect", "extra"}} {
		if code := Run(t.Context(), args, f.cfg); code != ExitUsage {
			t.Fatal(args, code)
		}
	}
}

func TestPlacementProfileCLI(t *testing.T) {
	f := newClientFixture(t)
	c := &placementClient{}
	f.cfg.API.Placements = c
	var saved v1.PutPlacementProfileResponse
	f.decode(t, f.run(t, "placement", "profile", "add", "box", "--driver", "container", "--label", "Build box", "--checkout-mode", "clone", "--isolation", "container", "--pass-environment", "TOKEN", "--pass-environment", "PATH", "--set", "count=2", "enabled=true", "image=alpine", "--json"), &saved)
	p := c.put.Profile
	if p.Name != "box" || p.Driver != "container" || p.Label != "Build box" || p.CheckoutMode != "clone" || p.Isolation != "container" || strings.Join(p.PassEnvironment, ",") != "TOKEN,PATH" || p.Config.Fields["count"].GetNumberValue() != 2 || !p.Config.Fields["enabled"].GetBoolValue() || p.Config.Fields["image"].GetStringValue() != "alpine" || c.put.GetExpectedRevision() != 7 {
		t.Fatal(c.put)
	}
	var listed v1.ListPlacementProfilesResponse
	f.decode(t, f.run(t, "placement", "profile", "list", "--json"), &listed)
	if len(listed.Profiles) != 1 || listed.Profiles[0].Name != "box" {
		t.Fatal(&listed)
	}
	if code := Run(t.Context(), []string{"placement", "profile", "add", "box"}, f.cfg); code != ExitUsage {
		t.Fatal(code)
	}
	if p.WarmLimit != nil {
		t.Fatalf("an unset warm limit was sent: %d", p.GetWarmLimit())
	}
	f.run(t, "placement", "profile", "put", "box", "--set", "image=debian", "--warm-limit", "0")
	if c.put.Profile.Driver != "host" || c.put.Profile.Config.Fields["image"].GetStringValue() != "debian" || c.put.Profile.WarmLimit == nil || c.put.Profile.GetWarmLimit() != 0 {
		t.Fatal(c.put)
	}
	f.run(t, "placement", "profile", "remove", "box")
	if c.deleted.Name != "box" || c.deleted.GetExpectedRevision() != 7 {
		t.Fatal(c.deleted)
	}
	f.run(t, "placement", "drivers", "--json")
	for _, args := range [][]string{{"drivers", "extra", "more"}, {"profile", "list", "extra"}, {"profile", "unknown"}, {"profile", "add"}, {"profile", "put", "box", "broken"}, {"profile", "put", "box", "=value"}, {"profile", "remove", "box", "extra"}} {
		if code := Run(t.Context(), append([]string{"placement"}, args...), f.cfg); code != ExitUsage {
			t.Fatalf("%v: %d", args, code)
		}
	}
}

func (c *placementClient) SetDefaultPlacement(_ context.Context, r *connect.Request[v1.SetDefaultPlacementRequest]) (*connect.Response[v1.SetDefaultPlacementResponse], error) {
	c.setDefault = r.Msg
	return connect.NewResponse(&v1.SetDefaultPlacementResponse{Profile: r.Msg.Profile, Revision: 10}), nil
}

func TestPlacementDefaultCLI(t *testing.T) {
	f := newClientFixture(t)
	c := &placementClient{}
	f.cfg.API.Placements = c
	var current v1.GetRepositoryPlacementResponse
	f.decode(t, f.run(t, "placement", "default", "--repo", f.repo, "--json"), &current)
	if current.Profile != "local" {
		t.Fatal(&current)
	}
	for _, profile := range []string{"box", ""} {
		f.run(t, "placement", "default", profile, "--repo", f.repo)
		if c.set.RepositoryId != f.repo || c.set.Profile != profile || c.set.GetExpectedRevision() != 9 {
			t.Fatal(c.set)
		}
	}
	f.run(t, "placement", "default", "box", "--installation")
	if c.setDefault.GetProfile() != "box" || c.setDefault.ExpectedRevision == nil {
		t.Fatal(c.setDefault)
	}
	if code := Run(t.Context(), []string{"placement", "default", "box", "--installation", "--repo", f.repo}, f.cfg); code != ExitUsage {
		t.Fatal(code)
	}
}

type placementCreateLifecycle struct {
	corev1connect.LifecycleServiceClient
	item *v1.Item
	t    *testing.T
}

func (c placementCreateLifecycle) CreateAndStartItem(_ context.Context, r *connect.Request[v1.CreateAndStartItemRequest]) (*connect.Response[v1.CreateAndStartItemResponse], error) {
	if r.Msg.Item.PlacementProfile != "box" {
		c.t.Fatal(r.Msg)
	}
	return connect.NewResponse(&v1.CreateAndStartItemResponse{Item: c.item}), nil
}

func TestPlacementSelectionReachesAPI(t *testing.T) {
	f := newClientFixture(t)
	item := f.create(t, "Start")
	f.cfg.API.Items = captureTemplateItems{ItemServiceClient: f.cfg.API.Items, create: func(r *v1.CreateItemRequest) {
		if r.PlacementProfile != "box" || r.AgentProfile != "test" {
			t.Fatal(r)
		}
	}}
	f.run(t, "new", "--repo", f.repo, "--title", "Placed", "--agent", "test", "--place", "box", "--json")
	f.cfg.API.Lifecycle = captureLifecycle{LifecycleServiceClient: f.cfg.API.Lifecycle, start: func(_ context.Context, r *connect.Request[v1.StartItemRequest]) (*connect.Response[v1.StartItemResponse], error) {
		if r.Msg.Start.PlacementProfile != "box" {
			t.Fatal(r.Msg)
		}
		return connect.NewResponse(&v1.StartItemResponse{Item: item}), nil
	}}
	f.run(t, "start", item.Id, "--place", "box", "--json")
	f.cfg.API.Lifecycle = placementCreateLifecycle{LifecycleServiceClient: f.cfg.API.Lifecycle, item: item, t: t}
	f.run(t, "new", "--repo", f.repo, "--title", "Placed start", "--place", "box", "--start", "--json")
	if code := Run(t.Context(), []string{"close", item.Id, "--place", "box"}, f.cfg); code != ExitUsage {
		t.Fatal(code)
	}
}
