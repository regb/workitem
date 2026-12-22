package daemonapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/regb/workitem/internal/app"
	itemcore "github.com/regb/workitem/internal/app/core/item"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	storepkg "github.com/regb/workitem/internal/store"
)

func Bind(application *app.App, native *storepkg.Store, client *coordinator.Client) {
	application.Store = newCoordinatorStore(native, client)
	application.DaemonSocketPath = client.SocketPath
	application.Coordinator = client
	application.ConversationProjectionObserver = coordinatorConversationObserver(client)
	application.WorkListObserver = coordinatorWorkListObserver(client)
	application.AttentionActivityReader = func(ctx context.Context, itemID string) (app.AttentionActivity, error) {
		requestCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		snapshot, err := client.AttentionActivity(requestCtx, itemID)
		if err != nil {
			return app.AttentionActivity{}, err
		}
		a := snapshot.Activity
		return app.AttentionActivity{LastRequestedAt: a.LastRequestedAt, LastCompletedAt: a.LastCompletedAt, LastDeferredAt: a.LastDeferredAt, LastReadAt: a.LastReadAt, LastUnreadAt: a.LastUnreadAt}, nil
	}
	application.Leases = client
	application.ControlOutcomes = coordinatorControlOutcomes{client: client}
}

// coordinatorStore makes the daemon the commit point for every mutation issued
// through App while keeping descriptions and Conversations available on disk.
type coordinatorStore struct {
	app.Store
	client *coordinator.Client
}

func newCoordinatorStore(base app.Store, client *coordinator.Client) app.Store {
	return &coordinatorStore{Store: base, client: client}
}

func (s *coordinatorStore) canonicalManifests() ([]model.Manifest, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.client.ListManifests(ctx)
}

func (s *coordinatorStore) ListManifests() ([]model.Manifest, []error) {
	manifests, err := s.canonicalManifests()
	if err != nil {
		return nil, []error{err}
	}
	return manifests, nil
}

func (s *coordinatorStore) LoadManifest(itemID string) (model.Manifest, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result, err := s.client.CanonicalManifest(ctx, itemID)
	return result.Manifest, err
}

func (s *coordinatorStore) Resolve(selector string) (model.Manifest, error) {
	// A whole ID names one item or none (see ResolveFromManifests): load it
	// alone rather than every item, which attention does for many items.
	if id := strings.ToUpper(strings.TrimSpace(selector)); model.ValidID(id) {
		manifest, err := s.LoadManifest(id)
		if errors.Is(err, apperr.NotFound) {
			return model.Manifest{}, storepkg.ErrNotFound
		}
		return manifest, err
	}
	manifests, err := s.canonicalManifests()
	if err != nil {
		return model.Manifest{}, err
	}
	return storepkg.ResolveFromManifests(manifests, selector, func(manifest model.Manifest) string {
		content, _ := os.ReadFile(filepath.Join(s.ItemDir(manifest.ID), model.DescriptionFilename))
		return string(content)
	})
}

func (s *coordinatorStore) ResolveActiveSlug(selector string) (model.Manifest, error) {
	manifests, err := s.canonicalManifests()
	if err != nil {
		return model.Manifest{}, err
	}
	return storepkg.ResolveActiveSlugFromManifests(manifests, selector)
}

func (s *coordinatorStore) FindByWorktree(checkoutPath string) (model.Manifest, error) {
	manifests, err := s.canonicalManifests()
	if err != nil {
		return model.Manifest{}, err
	}
	return storepkg.FindByWorktreeFromManifests(manifests, checkoutPath)
}

func (s *coordinatorStore) resources(itemID string) (coordinator.ItemResourcesResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.client.ItemResources(ctx, itemID)
}

func (s *coordinatorStore) LoadAgentRuntime(itemID string) (*model.AgentRuntime, error) {
	resources, err := s.resources(itemID)
	if err != nil || resources.Runtime == nil {
		return resources.Runtime, err
	}
	runtime := *resources.Runtime
	return &runtime, nil
}

func (s *coordinatorStore) LoadTerminalRuntime(itemID string) (*model.TerminalRuntime, error) {
	resources, err := s.resources(itemID)
	return resources.Terminal, err
}

func (s *coordinatorStore) execute(ctx context.Context, operation, itemID string, value any) error {
	commandID, err := model.NewID()
	if err != nil {
		return err
	}
	switch typed := value.(type) {
	case model.Event:
		if typed.Data == nil {
			typed.Data = map[string]any{}
		}
		typed.Data["command_id"] = commandID
		value = typed
	}
	payload := json.RawMessage("null")
	if value != nil {
		payload, err = json.Marshal(value)
		if err != nil {
			return err
		}
	}
	createdAt := time.Now().UTC()
	for attempt := 0; attempt < 16; attempt++ {
		requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		canonical, err := s.client.CanonicalManifest(requestCtx, itemID)
		cancel()
		if err != nil {
			return err
		}
		command := coordinator.StoreCommand{ID: commandID, ProtocolVersion: coordinator.ProtocolVersion, Operation: operation, ItemID: itemID, ExpectedRevision: &canonical.Revision, PayloadDigest: coordinator.StorePayloadDigest(payload), CreatedAt: createdAt}
		requestCtx, cancel = context.WithTimeout(ctx, 10*time.Second)
		_, err = s.client.ExecuteStoreCommand(requestCtx, coordinator.StoreCommandRequest{Command: command, Payload: payload})
		cancel()
		if err == nil {
			return nil
		}
		if !revisionConflict(err.Error()) {
			return err
		}
	}
	return fmt.Errorf("store command revision retries exhausted for %s", itemID)
}

func (s *coordinatorStore) CreateItem(ctx context.Context, manifest model.Manifest, events ...model.Event) error {
	commandID, err := model.NewID()
	if err != nil {
		return err
	}
	request := coordinator.CreateItemRequest{Command: coordinator.CreateItemCommand{ID: commandID, ProtocolVersion: coordinator.ProtocolVersion, Manifest: manifest, DescriptionDigest: coordinator.DescriptionDigest(""), Actor: model.ActorFrom(ctx), For: model.ActingOrigin(ctx).For, Cause: model.ActingOrigin(ctx).Cause, CreatedAt: manifest.CreatedAt}}
	requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, err = s.client.CreateItem(requestCtx, request)
	cancel()
	if err != nil {
		return err
	}
	for _, event := range events {
		if event.Type == "work_item.created" {
			continue
		}
		if err := s.AppendEvent(ctx, manifest.ID, event); err != nil {
			return err
		}
	}
	return nil
}

func (s *coordinatorStore) SaveManifest(ctx context.Context, manifest model.Manifest) error {
	if manifest.State == model.StateClosed {
		if len(manifest.Blockers) > 0 {
			return fmt.Errorf("closed items cannot retain blockers")
		}
		current, err := s.client.CanonicalManifest(ctx, manifest.ID)
		if err != nil {
			return err
		}
		if current.Manifest.State != model.StateClosed {
			// Closing clears blockers through the same typed transaction, including
			// clearance history. Other manifest edits must already be committed.
			comparable := manifest
			comparable.State = current.Manifest.State
			comparable.Slug = current.Manifest.Slug
			comparable.Resolution = current.Manifest.Resolution
			comparable.Blockers = current.Manifest.Blockers
			comparable.StateChangedAt = current.Manifest.StateChangedAt
			comparable.UpdatedAt = current.Manifest.UpdatedAt
			a, _ := json.Marshal(comparable)
			b, _ := json.Marshal(current.Manifest)
			if string(a) != string(b) {
				return fmt.Errorf("close must not include unrelated manifest changes")
			}
			_, _, err = s.mutateManifest(ctx, coordinator.ManifestCommand{Type: coordinator.CommandStateSet, ItemID: manifest.ID, TargetState: model.StateClosed, Resolution: manifest.Resolution, CreatedAt: manifest.UpdatedAt})
			return err
		}
	}
	return s.execute(ctx, coordinator.StoreManifestSave, manifest.ID, manifest)
}

func (s *coordinatorStore) mutateManifest(ctx context.Context, command coordinator.ManifestCommand) (model.Manifest, coordinator.ManifestCommandResult, error) {
	id, err := model.NewID()
	if err != nil {
		return model.Manifest{}, coordinator.ManifestCommandResult{}, err
	}
	command.ID = id
	origin := model.ActingOrigin(ctx)
	command.Actor, command.For, command.Cause = origin.Actor, origin.For, origin.Cause
	command.ProtocolVersion = coordinator.ProtocolVersion
	for attempt := 0; attempt < 8; attempt++ {
		requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		before, err := s.client.CanonicalManifest(requestCtx, command.ItemID)
		cancel()
		if err != nil {
			return model.Manifest{}, coordinator.ManifestCommandResult{}, err
		}
		command.ExpectedRevision = &before.Revision
		requestCtx, cancel = context.WithTimeout(ctx, 5*time.Second)
		result, err := s.client.ExecuteManifestCommand(requestCtx, command)
		cancel()
		if err != nil && revisionConflict(err.Error()) {
			continue
		}
		return before.Manifest, result, err
	}
	return model.Manifest{}, coordinator.ManifestCommandResult{}, fmt.Errorf("manifest command revision retries exhausted")
}

func (s *coordinatorStore) AddBlockers(ctx context.Context, id string, blockers []model.Blocker, at time.Time) (itemcore.BlockerResult, error) {
	before, result, err := s.mutateManifest(ctx, coordinator.ManifestCommand{Type: coordinator.CommandBlockerAdd, ItemID: id, Blockers: blockers, CreatedAt: at})
	if err != nil {
		return itemcore.BlockerResult{}, err
	}
	return itemcore.BlockerMutationResult(before, result.Manifest, result.Changed, at), nil
}
func (s *coordinatorStore) AppendEvent(ctx context.Context, id string, event model.Event) error {
	return s.execute(ctx, coordinator.StoreEventAppend, id, event)
}
func (s *coordinatorStore) ReadEvents(id string) ([]model.Event, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.client.ItemEvents(ctx, id)
}
func (s *coordinatorStore) SaveTerminalRuntime(ctx context.Context, id string, runtime model.TerminalRuntime) error {
	return s.execute(ctx, coordinator.StoreTerminalRuntimeSave, id, runtime)
}
func (s *coordinatorStore) RemoveTerminalRuntime(ctx context.Context, id string) error {
	return s.execute(ctx, coordinator.StoreTerminalRuntimeRemove, id, nil)
}
func (s *coordinatorStore) SaveAgentRuntime(ctx context.Context, id string, runtime model.AgentRuntime) error {
	err := s.execute(ctx, coordinator.StoreAgentRuntimeSave, id, runtime)
	if err == nil || runtime.StoppedAt == nil || !otherBuild(err) {
		return err
	}
	// wi was updated while this host's agent ran: the daemon takes only
	// events from it. How the agent ended is one.
	reportCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = s.client.IngestRuntimeEvent(reportCtx, coordinator.RuntimeSemanticEvent{ID: "ended-" + runtime.ID, RuntimeID: runtime.ID, WorkItemID: id, Type: coordinator.EventRuntimeEnded, Timestamp: runtime.StoppedAt.UTC(), State: runtime.State, Problem: runtime.Problem})
	return err
}

// otherBuild reports a daemon that refused this process as one of another
// build.
func otherBuild(err error) bool {
	var compatibility *coordinator.CompatibilityError
	var protocol *coordinator.ProtocolError
	return errors.As(err, &compatibility) || errors.As(err, &protocol) && (protocol.Code == "build_mismatch" || protocol.Code == "schema_mismatch")
}
func (s *coordinatorStore) RemoveItem(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.execute(ctx, coordinator.StoreItemDelete, id, nil)
}

func revisionConflict(message string) bool { return strings.Contains(message, "revision conflict") }
