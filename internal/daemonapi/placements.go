package daemonapi

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"google.golang.org/protobuf/types/known/structpb"
)

func placementProfileAPI(p model.PlacementProfile) *v1.PlacementProfile {
	config, _ := structpb.NewStruct(p.Config)
	out := &v1.PlacementProfile{Name: p.Name, Driver: p.Driver, Label: p.Label, Config: config, PassEnvironment: p.PassEnvironment, Environment: p.Environment, EnvironmentSecrets: p.EnvironmentSecrets, CheckoutMode: p.CheckoutMode, Isolation: p.Isolation, PoolLimit: uint32(p.PoolLimit)}
	if p.WarmLimit != nil {
		limit := uint32(*p.WarmLimit)
		out.WarmLimit = &limit
	}
	if p.OrphanTimeoutSeconds > 0 {
		seconds := uint32(p.OrphanTimeoutSeconds)
		out.OrphanTimeoutSeconds = &seconds
	}
	return out
}
func (s *Server) visiblePlacementProfiles(ctx context.Context, record model.PlacementProfiles) []*v1.PlacementProfile {
	out := []*v1.PlacementProfile{}
	for _, p := range append([]model.PlacementProfile{model.LocalPlacementProfile()}, record.Profiles...) {
		level, err := s.targetAccess(ctx, caller(ctx).principal.String(), model.AccessTarget{Kind: model.AccessTargetPlacementProfile, ID: p.Name})
		if err == nil && level >= model.AccessView {
			out = append(out, placementProfileAPI(p))
		}
	}
	return out
}
func (s *Server) ListPlacementProfiles(ctx context.Context, req *connect.Request[v1.ListPlacementProfilesRequest]) (*connect.Response[v1.ListPlacementProfilesResponse], error) {
	record, err := s.Local.PlacementProfiles(ctx)
	return response(&v1.ListPlacementProfilesResponse{Profiles: s.visiblePlacementProfiles(ctx, record), Revision: record.Revision, DefaultProfile: record.DefaultFor("")}, err)
}
func (s *Server) PutPlacementProfile(ctx context.Context, req *connect.Request[v1.PutPlacementProfileRequest]) (*connect.Response[v1.PutPlacementProfileResponse], error) {
	p := req.Msg.Profile
	if p == nil {
		return nil, invalid("profile is required")
	}
	if p.PoolLimit > model.MaxPoolLimit {
		return nil, invalid(fmt.Sprintf("pool limit must be between 0 (no limit) and %d", model.MaxPoolLimit))
	}
	if p.WarmLimit != nil && *p.WarmLimit > model.MaxPoolLimit {
		return nil, invalid(fmt.Sprintf("warm limit must be between 0 (keep none warm) and %d", model.MaxPoolLimit))
	}
	value := model.PlacementProfile{Name: p.Name, Driver: p.Driver, Label: p.Label, PassEnvironment: p.PassEnvironment, Environment: p.Environment, EnvironmentSecrets: p.EnvironmentSecrets, CheckoutMode: p.CheckoutMode, Isolation: p.Isolation, PoolLimit: int(p.PoolLimit)}
	if p.WarmLimit != nil {
		limit := int(*p.WarmLimit)
		value.WarmLimit = &limit
	}
	if p.OrphanTimeoutSeconds != nil {
		if *p.OrphanTimeoutSeconds == 0 {
			return nil, invalid("orphan timeout must be at least 1 second; leave it unset for the default")
		}
		value.OrphanTimeoutSeconds = int(*p.OrphanTimeoutSeconds)
	}
	if value.CheckoutMode == "" {
		value.CheckoutMode = "worktree"
	}
	if value.Isolation == "" {
		value.Isolation = "none"
	}
	if p.Config != nil {
		value.Config = p.Config.AsMap()
	}
	if err := value.Validate(); err != nil {
		return nil, invalid(err.Error())
	}
	current, err := s.Local.PlacementProfiles(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	existing, ok := current.Find(value.Name)
	if !ok && !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("creating a placement profile requires installation admin"))
	}
	// A sandbox profile's settings decide what every item on it reaches of
	// the host: a grantee with manage on it could widen a sandbox others
	// rely on. Changing one, or turning a profile into one, is the
	// installation admin's.
	if ok && (s.App.PlacementRegistry.Sandbox(existing.Driver) || s.App.PlacementRegistry.Sandbox(value.Driver)) && !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("changing a sandbox placement profile requires installation admin"))
	}
	// A profile's environment acts on every item placed with it: pointing
	// gh at another login, say. Changing it is the installation admin's.
	if ok && !maps.Equal(existing.Environment, value.Environment) && !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("changing a placement profile's environment requires installation admin"))
	}
	// Its secrets are logins given to every agent placed with it.
	if ok && !maps.Equal(existing.EnvironmentSecrets, value.EnvironmentSecrets) && !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("changing a placement profile's environment secrets requires installation admin"))
	}
	// So does its driver, which holds the secrets its settings name: another
	// setting could send one elsewhere.
	if ok && (namesSecrets(existing) || namesSecrets(value)) && !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("changing a placement profile whose driver is given a secret requires installation admin"))
	}
	if err := s.requireTargetLevel(ctx, corev1connect.PlacementProfileServicePutPlacementProfileProcedure, model.AccessTarget{Kind: model.AccessTargetPlacementProfile, ID: value.Name}, model.AccessManage); err != nil {
		return nil, err
	}
	if _, _, err := s.App.PlacementRegistry.Profile(ctx, value); err != nil {
		return nil, invalid(err.Error())
	}
	result, err := s.Local.ChangePlacementProfile(ctx, coordinator.ChangePlacementProfileCommand{Actor: model.ActorFrom(ctx), ExpectedRevision: req.Msg.ExpectedRevision, Put: &value})
	return response(&v1.PutPlacementProfileResponse{Profiles: s.visiblePlacementProfiles(ctx, result), Revision: result.Revision}, err)
}

// driverSecrets are the secrets a profile's driver settings name, by setting.
func driverSecrets(p model.PlacementProfile) map[string]string {
	config, err := json.Marshal(p.Config)
	if err != nil {
		return nil
	}
	_, secrets, _ := slotprotocol.SplitSecrets(config)
	return secrets
}

func namesSecrets(p model.PlacementProfile) bool { return len(driverSecrets(p)) > 0 }

func (s *Server) DeletePlacementProfile(ctx context.Context, req *connect.Request[v1.DeletePlacementProfileRequest]) (*connect.Response[v1.DeletePlacementProfileResponse], error) {
	if !model.ValidPlacementProfileName(req.Msg.Name) {
		return nil, invalid("valid profile name is required")
	}
	if err := s.requireTargetLevel(ctx, corev1connect.PlacementProfileServiceDeletePlacementProfileProcedure, model.AccessTarget{Kind: model.AccessTargetPlacementProfile, ID: req.Msg.Name}, model.AccessManage); err != nil {
		return nil, err
	}
	result, err := s.Local.ChangePlacementProfile(ctx, coordinator.ChangePlacementProfileCommand{Actor: model.ActorFrom(ctx), ExpectedRevision: req.Msg.ExpectedRevision, Remove: req.Msg.Name})
	return response(&v1.DeletePlacementProfileResponse{Profiles: s.visiblePlacementProfiles(ctx, result), Revision: result.Revision}, err)
}
func (s *Server) ListSlotDrivers(ctx context.Context, req *connect.Request[v1.ListSlotDriversRequest]) (*connect.Response[v1.ListSlotDriversResponse], error) {
	out := &v1.ListSlotDriversResponse{Drivers: []*v1.SlotDriver{}}
	for _, name := range s.App.PlacementRegistry.Names() {
		builtIn := s.App.PlacementRegistry.BuiltIn(name)
		backend, err := s.App.PlacementRegistry.Driver(name, nil, nil, "")
		var description slotprotocol.Description
		if err == nil {
			description, err = backend.Describe(ctx)
		}
		if err != nil {
			// One broken executable does not hide the other drivers.
			out.Drivers = append(out.Drivers, &v1.SlotDriver{Name: name, BuiltIn: builtIn, Error: err.Error()})
			continue
		}
		settings := []*v1.SlotDriverSetting{}
		for _, setting := range description.Settings {
			settings = append(settings, &v1.SlotDriverSetting{Name: setting.Name, Type: setting.Type, Description: setting.Description, Required: setting.Required, Values: setting.Values, Secret: setting.Secret})
		}
		out.Drivers = append(out.Drivers, &v1.SlotDriver{Name: name, BuiltIn: builtIn, Settings: settings, Isolation: description.Capabilities.Isolation, Version: description.Version, Mount: description.Capabilities.Mount, Sockets: description.Capabilities.Sockets, Stop: description.Capabilities.Stop, Persistent: description.Capabilities.Persistent, Tty: description.Capabilities.TTY})
	}
	return response(out, nil)
}
func (s *Server) GetRepositoryPlacement(ctx context.Context, req *connect.Request[v1.GetRepositoryPlacementRequest]) (*connect.Response[v1.GetRepositoryPlacementResponse], error) {
	if _, err := s.repo(ctx, req.Msg.RepositoryId); err != nil {
		return nil, err
	}
	if err := s.requireTargetLevel(ctx, corev1connect.PlacementProfileServiceGetRepositoryPlacementProcedure, model.AccessTarget{Kind: model.AccessTargetRepository, ID: req.Msg.RepositoryId}, model.AccessView); err != nil {
		return nil, err
	}
	record, err := s.Local.PlacementProfiles(ctx)
	return response(&v1.GetRepositoryPlacementResponse{Profile: record.RepositoryDefaults[req.Msg.RepositoryId], Revision: record.Revision, EffectiveProfile: record.DefaultFor(req.Msg.RepositoryId)}, err)
}

func (s *Server) SetDefaultPlacement(ctx context.Context, req *connect.Request[v1.SetDefaultPlacementRequest]) (*connect.Response[v1.SetDefaultPlacementResponse], error) {
	if !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("the installation's default placement requires installation admin"))
	}
	if req.Msg.Profile != "" {
		if _, err := s.resolvePlacementProfile(ctx, req.Msg.Profile, ""); err != nil {
			return nil, err
		}
	}
	record, err := s.Local.ChangePlacementProfile(ctx, coordinator.ChangePlacementProfileCommand{Actor: model.ActorFrom(ctx), ExpectedRevision: req.Msg.ExpectedRevision, SetDefault: true, DefaultProfile: req.Msg.Profile})
	return response(&v1.SetDefaultPlacementResponse{Profile: record.DefaultFor(""), Revision: record.Revision}, err)
}
func (s *Server) SetRepositoryPlacement(ctx context.Context, req *connect.Request[v1.SetRepositoryPlacementRequest]) (*connect.Response[v1.SetRepositoryPlacementResponse], error) {
	if _, err := s.repo(ctx, req.Msg.RepositoryId); err != nil {
		return nil, err
	}
	if !s.repositoryAdmin(caller(ctx).principal, req.Msg.RepositoryId) {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("repository default placement requires repository admin"))
	}
	if req.Msg.Profile != "" {
		if _, err := s.resolvePlacementProfile(ctx, req.Msg.Profile, req.Msg.RepositoryId); err != nil {
			return nil, err
		}
	}
	record, err := s.Local.ChangePlacementProfile(ctx, coordinator.ChangePlacementProfileCommand{Actor: model.ActorFrom(ctx), ExpectedRevision: req.Msg.ExpectedRevision, RepositoryID: req.Msg.RepositoryId, DefaultProfile: req.Msg.Profile})
	return response(&v1.SetRepositoryPlacementResponse{Profile: record.RepositoryDefaults[req.Msg.RepositoryId], Revision: record.Revision}, err)
}

func (s *Server) resolvePlacementProfile(ctx context.Context, name, repository string) (model.PlacementProfile, error) {
	record, err := s.Local.PlacementProfiles(ctx)
	if err != nil {
		return model.PlacementProfile{}, rpcError(err)
	}
	if name == "" && caller(ctx).principal.item() {
		own, err := s.canonical(ctx, caller(ctx).principal.itemID, 0)
		if err != nil {
			return model.PlacementProfile{}, err
		}
		name = own.Manifest.PlacementProfileName()
	}
	if name == "" {
		name = record.DefaultFor(repository)
	}
	p, ok := record.Find(name)
	if !ok {
		return p, connect.NewError(connect.CodeNotFound, fmt.Errorf("placement profile %q not found", name))
	}
	if err := s.requireTargetLevel(ctx, "place work", model.AccessTarget{Kind: model.AccessTargetPlacementProfile, ID: name}, model.AccessWrite); err != nil {
		return p, err
	}
	if err := s.requirePlacementIsolation(ctx, caller(ctx).principal.String(), p.Isolation); err != nil {
		return p, err
	}
	return p, nil
}

// A selection is not a perpetual grant to claim new resources.
func (s *Server) requireWorkspacePlacement(ctx context.Context, itemID string) error {
	item, err := s.canonical(ctx, itemID, 0)
	if err != nil {
		return err
	}
	if item.Manifest.Checkout.Claim != nil {
		return nil
	}
	_, err = s.resolvePlacementProfile(ctx, item.Manifest.PlacementProfileName(), item.Manifest.Repository.ID)
	return err
}
func (s *Server) itemIsolation(ctx context.Context, itemID string) (string, error) {
	item, err := s.canonical(ctx, itemID, 0)
	if err != nil {
		return "", err
	}
	if c := item.Manifest.Checkout.Claim; c != nil && c.Placement != nil {
		return c.Placement.Isolation, nil
	}
	record, err := s.Local.PlacementProfiles(ctx)
	if err != nil {
		return "", rpcError(err)
	}
	p, ok := record.Find(item.Manifest.PlacementProfileName())
	if !ok {
		return "", precondition("item placement profile no longer exists")
	}
	return p.Isolation, nil
}
func (s *Server) requirePlacementIsolation(ctx context.Context, subject, isolation string) error {
	own := model.PrincipalItem(subject)
	if own == "" {
		return nil
	}
	source, err := s.itemIsolation(ctx, own)
	if err != nil {
		return err
	}
	if model.IsolationRank(source) < 0 || model.IsolationRank(isolation) < 0 || model.IsolationRank(source) > model.IsolationRank(isolation) {
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("an agent in %s isolation cannot write work in %s isolation", source, isolation))
	}
	return nil
}
