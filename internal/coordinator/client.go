package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/version"
)

type Client struct {
	SocketPath    string
	BuildIdentity string
	counter       atomic.Uint64
	local         *Server
}

func (c *Client) Call(ctx context.Context, method string, payload any, result any) error {
	if c == nil || (c.SocketPath == "" && c.local == nil) {
		return errors.New("coordinator socket path is required")
	}
	var encoded json.RawMessage
	if payload != nil {
		value, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		encoded = value
	}
	if len(encoded) > MaxRequestBytes {
		return fmt.Errorf("coordinator request payload exceeds %d bytes", MaxRequestBytes)
	}
	requestID := fmt.Sprintf("client-%d-%d", time.Now().UnixNano(), c.counter.Add(1))
	buildIdentity := c.BuildIdentity
	if buildIdentity == "" {
		buildIdentity = version.BuildIdentity()
	}
	request := Request{ProtocolVersion: ProtocolVersion, SchemaVersion: SchemaVersion, BuildIdentity: buildIdentity, ID: requestID, Method: method, Payload: encoded}
	if c.local != nil {
		value, err := c.local.dispatch(ctx, request, AccessOperator)
		if err != nil {
			return err
		}
		if result != nil {
			if handOver(method, value, result) {
				return nil
			}
			data, err := json.Marshal(value)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(data, result); err != nil {
				return err
			}
			if method != MethodRepositorySource {
				return c.resolveResponseRepositories(ctx, result)
			}
		}
		return nil
	}
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "unix", c.SocketPath)
	if err != nil {
		return fmt.Errorf("connect to wi daemon: %w", err)
	}
	defer conn.Close()
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("coordinator connection is not a Unix socket")
	}
	if err := validatePeerOwnership(unixConn); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return fmt.Errorf("send coordinator request: %w", err)
	}
	var response Response
	if err := json.NewDecoder(io.LimitReader(conn, MaxResponseBytes+1)).Decode(&response); err != nil {
		return fmt.Errorf("read coordinator response: %w", err)
	}
	if response.ProtocolVersion != ProtocolVersion {
		return &CompatibilityError{Kind: "protocol", Expected: fmt.Sprint(ProtocolVersion), Actual: fmt.Sprint(response.ProtocolVersion)}
	}
	if response.ID != requestID {
		return fmt.Errorf("invalid coordinator response identity")
	}
	// Return health metadata even on build skew so replacement policy can
	// verify database compatibility before asking the existing writer to stop.
	if method == MethodStatus && response.OK && result != nil && len(response.Result) > 0 {
		if err := json.Unmarshal(response.Result, result); err != nil {
			return fmt.Errorf("decode coordinator status: %w", err)
		}
	}
	if method != MethodRuntimeEvent && response.BuildIdentity != buildIdentity {
		return &CompatibilityError{Kind: "build", Expected: buildIdentity, Actual: response.BuildIdentity}
	}
	if !response.OK {
		if response.Error == nil {
			return errors.New("coordinator rejected request")
		}
		return response.Error
	}
	if result != nil && len(response.Result) > 0 {
		if err := json.Unmarshal(response.Result, result); err != nil {
			return fmt.Errorf("decode coordinator result: %w", err)
		}
		if method != MethodRepositorySource {
			if err := c.resolveResponseRepositories(ctx, result); err != nil {
				return err
			}
		}
	}
	return nil
}

// handOver gives an in-process caller the result of a frequent read as it
// is, without encoding and decoding it. These methods build a result of their
// own for each call, that nothing else refers to, with its repositories
// resolved. It reports whether it did.
func handOver(method string, value, result any) bool {
	switch method {
	case MethodListManifests, MethodCanonicalManifest, MethodAgentObservation, MethodAttentionActivity, MethodItemResources, MethodActionability:
	default:
		return false
	}
	target, source := reflect.ValueOf(result), reflect.ValueOf(value)
	if target.Kind() != reflect.Pointer || target.IsNil() || source.Type() != target.Type().Elem() {
		return false
	}
	target.Elem().Set(source)
	return true
}

func (c *Client) Ping(ctx context.Context) error {
	var response struct {
		Pong bool `json:"pong"`
	}
	if err := c.Call(ctx, MethodPing, nil, &response); err != nil {
		return err
	}
	if !response.Pong {
		return errors.New("coordinator did not acknowledge ping")
	}
	return nil
}

func (c *Client) Status(ctx context.Context) (Status, error) {
	var status Status
	err := c.Call(ctx, MethodStatus, nil, &status)
	return status, err
}

func (c *Client) ManifestProjection(ctx context.Context) (ManifestProjectionResult, error) {
	var result ManifestProjectionResult
	err := c.Call(ctx, MethodListManifests, nil, &result)
	return result, err
}

func (c *Client) Conversation(ctx context.Context, itemID string) (ConversationProjectionResult, error) {
	var result ConversationProjectionResult
	err := c.Call(ctx, MethodConversation, ItemRequest{ItemID: itemID}, &result)
	return result, err
}

func (c *Client) AgentObservation(ctx context.Context, itemID string) (AgentObservationResult, error) {
	var result AgentObservationResult
	err := c.Call(ctx, MethodAgentObservation, ItemRequest{ItemID: itemID}, &result)
	return result, err
}

func (c *Client) ItemResources(ctx context.Context, itemID string) (ItemResourcesResult, error) {
	var result ItemResourcesResult
	err := c.Call(ctx, MethodItemResources, ItemRequest{ItemID: itemID}, &result)
	return result, err
}

func (c *Client) CanonicalManifest(ctx context.Context, itemID string) (CanonicalManifest, error) {
	var result CanonicalManifest
	err := c.Call(ctx, MethodCanonicalManifest, ItemRequest{ItemID: itemID}, &result)
	return result, err
}

func (c *Client) RuntimeEvents(ctx context.Context, request RuntimeEventsRequest) (RuntimeEventsResult, error) {
	var result RuntimeEventsResult
	err := c.Call(ctx, MethodRuntimeEvents, request, &result)
	return result, err
}

func (c *Client) EditItem(ctx context.Context, request EditItemRequest) (ManifestCommandResult, error) {
	var result ManifestCommandResult
	err := c.Call(ctx, MethodEditItem, request, &result)
	return result, err
}

func (c *Client) AttentionActivity(ctx context.Context, itemID string) (AttentionActivityResult, error) {
	var result AttentionActivityResult
	err := c.Call(ctx, MethodAttentionActivity, ItemRequest{ItemID: itemID}, &result)
	return result, err
}

func (c *Client) ItemEvents(ctx context.Context, itemID string) ([]model.Event, error) {
	var result ItemEventsResult
	err := c.Call(ctx, MethodItemEvents, ItemRequest{ItemID: itemID}, &result)
	return result.Events, err
}

func (c *Client) ActivityBarrier(ctx context.Context) (ActivityBarrierResult, error) {
	var result ActivityBarrierResult
	err := c.Call(ctx, MethodActivityBarrier, nil, &result)
	return result, err
}

func (c *Client) ActionabilitySnapshot(ctx context.Context, request ActionabilitySnapshotRequest) (ActionabilitySnapshotResult, error) {
	var result ActionabilitySnapshotResult
	err := c.Call(ctx, MethodActionability, request, &result)
	return result, err
}

func (c *Client) IngestRuntimeEvent(ctx context.Context, event RuntimeSemanticEvent) (RuntimeIngestResult, error) {
	var result RuntimeIngestResult
	err := c.Call(ctx, MethodRuntimeEvent, event, &result)
	return result, err
}

func (c *Client) ExecuteStoreCommand(ctx context.Context, request StoreCommandRequest) (StoreCommandResult, error) {
	var result StoreCommandResult
	err := c.Call(ctx, MethodStoreCommand, request, &result)
	return result, err
}

func (c *Client) CreateItem(ctx context.Context, request CreateItemRequest) (CreateItemResult, error) {
	var result CreateItemResult
	err := c.Call(ctx, MethodCreateItem, request, &result)
	return result, err
}

func (c *Client) ExecuteManifestCommand(ctx context.Context, command ManifestCommand) (ManifestCommandResult, error) {
	var result ManifestCommandResult
	err := c.Call(ctx, MethodManifestCommand, command, &result)
	return result, err
}

func (c *Client) ExecuteManifestCommandWithQueue(ctx context.Context, request ManifestCommandQueueRequest) (ManifestCommandQueueResult, error) {
	var result ManifestCommandQueueResult
	err := c.Call(ctx, MethodManifestQueue, request, &result)
	return result, err
}

func (c *Client) SetRepositoryArchived(ctx context.Context, command SetRepositoryArchivedCommand) (SetRepositoryArchivedResult, error) {
	var result SetRepositoryArchivedResult
	err := c.Call(ctx, MethodSetRepositoryArchived, command, &result)
	return result, err
}

func (c *Client) SetRepositoryUpstream(ctx context.Context, command SetRepositoryUpstreamCommand) (SetRepositoryUpstreamResult, error) {
	var result SetRepositoryUpstreamResult
	err := c.Call(ctx, MethodSetRepositoryUpstream, command, &result)
	return result, err
}
func (c *Client) RepositoryStatus(ctx context.Context, request RepositoryStatusRequest) (RepositoryStatusResult, error) {
	var result RepositoryStatusResult
	err := c.Call(ctx, MethodRepositoryStatus, request, &result)
	return result, err
}
func (c *Client) SyncRepository(ctx context.Context, request RepositorySyncRequest) (RepositorySyncResult, error) {
	var result RepositorySyncResult
	err := c.Call(ctx, MethodRepositorySync, request, &result)
	return result, err
}

func (c *Client) ListRepositories(ctx context.Context) ([]model.OwnedRepository, error) {
	var result []model.OwnedRepository
	err := c.Call(ctx, MethodListRepositories, struct{}{}, &result)
	return result, err
}

func (c *Client) RenameRepository(ctx context.Context, command RenameRepositoryCommand) (RenameRepositoryResult, error) {
	var result RenameRepositoryResult
	err := c.Call(ctx, MethodRenameRepository, command, &result)
	return result, err
}

func (c *Client) RegisterRepository(ctx context.Context, command RegisterRepositoryCommand) (RegisterRepositoryResult, error) {
	var result RegisterRepositoryResult
	err := c.Call(ctx, MethodRegisterRepository, command, &result)
	return result, err
}

func (c *Client) ListManifests(ctx context.Context) ([]model.Manifest, error) {
	result, err := c.ManifestProjection(ctx)
	return result.Manifests, err
}

func (c *Client) Lease(ctx context.Context, itemID string) (*model.ControlLease, error) {
	var result model.LeaseResult
	err := c.Call(ctx, MethodLeaseGet, ItemRequest{ItemID: itemID}, &result)
	return result.Lease, err
}

func (c *Client) AcquireLease(ctx context.Context, request model.LeaseRequest) (model.LeaseResult, error) {
	var result model.LeaseResult
	err := c.Call(ctx, MethodLeaseAcquire, request, &result)
	return result, err
}

// Changes waits up to request.WaitMillis for items to change after a revision.
func (c *Client) Changes(ctx context.Context, request ChangesRequest) (ChangesResult, error) {
	var result ChangesResult
	err := c.Call(ctx, MethodChangesWait, request, &result)
	return result, err
}

func (c *Client) ReleaseLease(ctx context.Context, request model.LeaseRequest) (model.LeaseResult, error) {
	var result model.LeaseResult
	err := c.Call(ctx, MethodLeaseRelease, request, &result)
	return result, err
}
