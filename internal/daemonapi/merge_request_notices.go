package daemonapi

import (
	"context"
	"encoding/json"
	"time"

	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// noticeMergeRequest holds a distinct notice until the requesting turn ends.
// Turn-answer notices cannot replace it, nor can it replace their reply text.
func (s *Server) noticeMergeRequest(ctx context.Context, itemID string) error {
	item, err := s.canonical(ctx, itemID, 0)
	if err != nil || !item.Manifest.Delegated() {
		return err
	}
	request, err := s.App.OutstandingMergeRequest(ctx, resolve(itemID))
	if err != nil || request == nil {
		return err
	}
	notice := heldNotice{Receiver: model.PrincipalItem(item.Manifest.Owner), Sender: itemID, Kind: "merge_request", EventID: "merge-request-" + itemID + "-" + request.ID, RequestID: request.ID, HeldAt: time.Now().UTC()}
	value, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	if err := s.Core.Database().UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: notice.key(), Value: value}}); err != nil {
		return err
	}
	s.deliverHeld(ctx, notice.Receiver)
	return nil
}

// A requesting item settling makes its owner's held request deliverable.
func (s *Server) deliverRequestsFrom(ctx context.Context, sender string) {
	for range 20 {
		if !s.App.AgentBusy(ctx, sender) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	held, err := s.heldFor("")
	if err != nil {
		return
	}
	for _, notice := range held {
		if notice.Kind == "merge_request" && notice.Sender == sender {
			s.deliverHeldSoon(ctx, notice.Receiver)
		}
	}
}
