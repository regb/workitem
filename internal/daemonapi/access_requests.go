package daemonapi

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// An item's agent refused for want of a level on an item asks, in effect,
// for that level: the daemon remembers the request so a person can grant it
// where they see it, or dismiss it. Requests are coordinator records, so a
// daemon restart keeps them, bounded; one goes once the agent has the
// level, or when either item closes. A request of an item a person owns is
// that item's ACCESS action.

// accessRequestsProjection records access requests by subject and item.
const accessRequestsProjection = "access_requests"

// maxAccessRequests bounds the requests remembered.
const maxAccessRequests = 500

type accessRequestKey struct{ subject, itemID string }

func (k accessRequestKey) String() string { return k.subject + "/" + k.itemID }

type accessRequest struct {
	Subject   string            `json:"subject"`
	ItemID    string            `json:"item_id"`
	Needed    model.AccessLevel `json:"needed"`
	Has       model.AccessLevel `json:"has"`
	Procedure string            `json:"procedure"`
	At        time.Time         `json:"at"`
	Refusals  uint32            `json:"refusals"`
}

type targetNoticeKey struct {
	subject string
	target  model.AccessTarget
}

// accessRequests caches the projection: it is read once, then written
// through.
type accessRequests struct {
	mu       sync.Mutex
	loaded   bool
	requests map[accessRequestKey]*accessRequest
	// Target refusals only deduplicate owner notices. Public access requests
	// remain item-only until their API can name nonitem targets.
	targetNotices map[targetNoticeKey]model.AccessLevel
}

func (r *accessRequests) forgetTargetNotice(subject string, target model.AccessTarget) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.targetNotices, targetNoticeKey{subject: subject, target: target})
}

func (r *accessRequests) recordTargetNotice(subject string, target model.AccessTarget, needed model.AccessLevel) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.targetNotices == nil {
		r.targetNotices = map[targetNoticeKey]model.AccessLevel{}
	}
	key := targetNoticeKey{subject: subject, target: target}
	if r.targetNotices[key] >= needed {
		return false
	}
	if len(r.targetNotices) >= maxAccessRequests {
		for old := range r.targetNotices {
			delete(r.targetNotices, old)
			break
		}
	}
	r.targetNotices[key] = needed
	return true
}

// load reads the stored requests once. A malformed record is skipped, and
// removed, rather than failing every read: the next refusal records it
// again. Callers hold r.mu.
func (r *accessRequests) load(database *coordinator.Database) error {
	if r.loaded {
		return nil
	}
	raw, err := database.ListProjection(accessRequestsProjection)
	if err != nil {
		return err
	}
	requests := map[accessRequestKey]*accessRequest{}
	var malformed []coordinator.ProjectionUpdate
	for key, value := range raw {
		var request accessRequest
		if json.Unmarshal(value, &request) != nil || request.Subject == "" || request.ItemID == "" || (accessRequestKey{request.Subject, request.ItemID}).String() != key {
			malformed = append(malformed, coordinator.ProjectionUpdate{Projection: accessRequestsProjection, Key: key, Delete: true})
			continue
		}
		requests[accessRequestKey{request.Subject, request.ItemID}] = &request
	}
	if len(malformed) > 0 {
		if err := database.UpdateProjections(malformed); err != nil {
			return err
		}
	}
	r.requests, r.loaded = requests, true
	return nil
}

// record remembers a refusal, keeping the highest level needed, and
// reports whether it asks for something new: a first refusal, or a higher
// level.
func (r *accessRequests) record(database *coordinator.Database, subject, itemID, procedure string, needed, has model.AccessLevel) (raised bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.load(database); err != nil {
		return false, err
	}
	key := accessRequestKey{subject, itemID}
	current := accessRequest{Subject: subject, ItemID: itemID}
	if stored := r.requests[key]; stored != nil {
		current = *stored
	}
	if needed > current.Needed {
		current.Needed, raised = needed, true
	}
	current.Has, current.Procedure, current.At = has, procedure, time.Now().UTC()
	current.Refusals++
	value, err := json.Marshal(current)
	if err != nil {
		return false, err
	}
	updates := []coordinator.ProjectionUpdate{{Projection: accessRequestsProjection, Key: key.String(), Value: value}}
	// The oldest requests go beyond the bound.
	var evicted []accessRequestKey
	if _, exists := r.requests[key]; !exists && len(r.requests) >= maxAccessRequests {
		keys := make([]accessRequestKey, 0, len(r.requests))
		for k := range r.requests {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return r.requests[keys[i]].At.Before(r.requests[keys[j]].At) })
		evicted = keys[:len(r.requests)-maxAccessRequests+1]
		for _, k := range evicted {
			updates = append(updates, coordinator.ProjectionUpdate{Projection: accessRequestsProjection, Key: k.String(), Delete: true})
		}
	}
	if err := database.UpdateProjections(updates); err != nil {
		return false, err
	}
	for _, k := range evicted {
		delete(r.requests, k)
	}
	r.requests[key] = &current
	return raised, nil
}

// forget removes a request and reports whether there was one.
func (r *accessRequests) forget(database *coordinator.Database, subject, itemID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.load(database); err != nil {
		return false, err
	}
	key := accessRequestKey{subject, itemID}
	if _, found := r.requests[key]; !found {
		return false, nil
	}
	if err := database.UpdateProjections([]coordinator.ProjectionUpdate{{Projection: accessRequestsProjection, Key: key.String(), Delete: true}}); err != nil {
		return false, err
	}
	delete(r.requests, key)
	return true, nil
}

// snapshot copies the requests of subject, or every request when it is
// empty.
func (r *accessRequests) snapshot(database *coordinator.Database, subject string) ([]accessRequest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.load(database); err != nil {
		return nil, err
	}
	var out []accessRequest
	for k, v := range r.requests {
		if subject == "" || k.subject == subject {
			out = append(out, *v)
		}
	}
	return out, nil
}

// pendingAccessRequests lists the requests of subject, or every one, that
// still wait, latest first, with the level each subject has now. A request
// the agent's access now meets, or with either item closed or gone, is
// done: it is forgotten.
func (s *Server) pendingAccessRequests(ctx context.Context, subject string) ([]*v1.AccessRequest, error) {
	database := s.Core.Database()
	requests, err := s.accessRequests.snapshot(database, subject)
	if err != nil {
		return nil, rpcError(err)
	}
	out := []*v1.AccessRequest{}
	for _, request := range requests {
		has, err := s.itemAccess(ctx, request.Subject, request.ItemID)
		done := err != nil || has >= request.Needed || s.closedOrGone(ctx, request.ItemID) || s.closedOrGone(ctx, model.PrincipalItem(request.Subject))
		if done {
			if ctx.Err() != nil {
				return nil, rpcError(ctx.Err())
			}
			if _, err := s.accessRequests.forget(database, request.Subject, request.ItemID); err != nil {
				return nil, rpcError(err)
			}
			continue
		}
		out = append(out, &v1.AccessRequest{Subject: request.Subject, ItemId: request.ItemID, Needed: v1.AccessLevel(request.Needed), Has: v1.AccessLevel(has), Procedure: request.Procedure, LastRefusedAt: stamp(request.At), Refusals: request.Refusals})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].LastRefusedAt.AsTime().After(out[j].LastRefusedAt.AsTime())
	})
	return out, nil
}

// closedOrGone reports an item closed, or one that no longer exists.
func (s *Server) closedOrGone(ctx context.Context, itemID string) bool {
	m, err := s.Local.CanonicalManifest(ctx, itemID)
	if err != nil {
		return ctx.Err() == nil && connect.CodeOf(rpcError(err)) == connect.CodeNotFound
	}
	return m.Manifest.State == model.StateClosed
}

func (s *Server) ListAccessRequests(ctx context.Context, req *connect.Request[v1.ListAccessRequestsRequest]) (*connect.Response[v1.ListAccessRequestsResponse], error) {
	subject := strings.TrimSpace(req.Msg.Subject)
	if subject != "" && model.PrincipalItem(subject) == "" {
		return nil, invalid("subject must be an item's agent, item:<id>")
	}
	requests, err := s.pendingAccessRequests(ctx, subject)
	if err != nil {
		return nil, err
	}
	return response(&v1.ListAccessRequestsResponse{Requests: requests}, nil)
}

func (s *Server) DismissAccessRequest(ctx context.Context, req *connect.Request[v1.DismissAccessRequestRequest]) (*connect.Response[v1.DismissAccessRequestResponse], error) {
	found, err := s.accessRequests.forget(s.Core.Database(), strings.TrimSpace(req.Msg.Subject), strings.TrimSpace(req.Msg.ItemId))
	if err != nil {
		return nil, rpcError(err)
	}
	if !found {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no access request of %s on %s", req.Msg.Subject, req.Msg.ItemId))
	}
	return response(&v1.DismissAccessRequestResponse{}, nil)
}
