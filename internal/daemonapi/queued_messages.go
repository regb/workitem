package daemonapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"connectrpc.com/connect"
	driver "github.com/regb/workitem/agentdriver/protocol"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// A follow-up sent while its agent works is held by the daemon, not queued
// in the agent's driver: once there, it could not be taken back. Held
// follow-ups are coordinator records, so they survive a daemon restart and
// wait while the agent is stopped. When the agent settles, the oldest is
// delivered as a prompt; the next waits for the turn that prompt starts to
// end, so each keeps its place and gets its own turn. Until it is
// delivered, WithdrawMessage takes it back.
//
// Delivery and withdrawal both hold the item's lock, so a message is either
// withdrawn or handed to the agent, never both. Once handed, it has a
// message receipt, and withdrawing it is refused.

// queuedMessagesProjection records held follow-ups by item and message.
const queuedMessagesProjection = "queued_messages"

// queueClient is the client the daemon delivers held follow-ups as when no
// client holds the item's control.
const queueClient = "wi-follow-up"

type queuedImage struct {
	MIMEType string `json:"mime_type"`
	Data     []byte `json:"data"`
}

type queuedMessage struct {
	ItemID      string        `json:"item_id"`
	MessageID   string        `json:"message_id"`
	Text        string        `json:"text"`
	Images      []queuedImage `json:"images,omitempty"`
	Origin      model.Origin  `json:"origin"`
	AwaitsReply bool          `json:"awaits_reply,omitempty"`
	QueuedAt    time.Time     `json:"queued_at"`
	// Attempts counts failed deliveries; a message is dropped after
	// maxNoticeAttempts, as a notice is.
	Attempts int `json:"attempts,omitempty"`
}

func queuedKey(itemID, messageID string) string {
	sum := sha256.Sum256([]byte(messageID))
	return itemID + "/" + hex.EncodeToString(sum[:])
}

func (q queuedMessage) key() string { return queuedKey(q.ItemID, q.MessageID) }

// queuedFor lists the follow-ups held for itemID, or for every item when it
// is empty, in delivery order.
func (s *Server) queuedFor(itemID string) ([]queuedMessage, error) {
	raw, err := s.Core.Database().ListProjection(queuedMessagesProjection)
	if err != nil {
		return nil, err
	}
	var out []queuedMessage
	for _, value := range raw {
		var queued queuedMessage
		if json.Unmarshal(value, &queued) != nil || (itemID != "" && queued.ItemID != itemID) {
			continue
		}
		out = append(out, queued)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].QueuedAt.Equal(out[j].QueuedAt) {
			return out[i].QueuedAt.Before(out[j].QueuedAt)
		}
		return out[i].MessageID < out[j].MessageID
	})
	return out, nil
}

func (s *Server) queuedMessage(itemID, messageID string) (queuedMessage, bool, error) {
	var queued queuedMessage
	found, err := s.Core.Database().ReadProjection(queuedMessagesProjection, queuedKey(itemID, messageID), &queued)
	return queued, found, err
}

func (s *Server) putQueued(queued queuedMessage) error {
	value, err := json.Marshal(queued)
	if err != nil {
		return err
	}
	return s.Core.Database().UpdateProjections([]coordinator.ProjectionUpdate{{Projection: queuedMessagesProjection, Key: queued.key(), Value: value}})
}

func (s *Server) deleteQueued(itemID, messageID string) error {
	return s.Core.Database().UpdateProjections([]coordinator.ProjectionUpdate{{Projection: queuedMessagesProjection, Key: queuedKey(itemID, messageID), Delete: true}})
}

// queueMessage holds a follow-up behind those already held for its item.
// The caller holds the item's lock.
func (s *Server) queueMessage(ctx context.Context, r *v1.SendMessageRequest, held []queuedMessage) error {
	at := time.Now().UTC()
	// Strictly after the last held one, whatever the clock says.
	if n := len(held); n > 0 && !at.After(held[n-1].QueuedAt) {
		at = held[n-1].QueuedAt.Add(time.Nanosecond)
	}
	queued := queuedMessage{ItemID: r.ItemId, MessageID: r.ClientMessageId, Text: r.Text, Origin: model.ActingOrigin(ctx), AwaitsReply: r.AwaitsReply, QueuedAt: at}
	for _, image := range r.Images {
		queued.Images = append(queued.Images, queuedImage{MIMEType: image.MimeType, Data: image.Data})
	}
	return s.putQueued(queued)
}

// dequeuingKey marks a send that delivers a held follow-up: it must reach
// the agent, not be held again.
type dequeuingKey struct{}

func dequeuing(ctx context.Context) bool { v, _ := ctx.Value(dequeuingKey{}).(bool); return v }

// deliverQueued prompts itemID's agent with its oldest held follow-up, if
// the agent runs and is not at work. It reports whether it delivered one.
// A stopped agent keeps its follow-ups until it runs again; a closed item
// drops them.
func (s *Server) deliverQueued(ctx context.Context, itemID string) bool {
	unlock := s.lock(itemID)
	defer unlock()
	held, err := s.queuedFor(itemID)
	if err != nil || len(held) == 0 {
		return false
	}
	if current, err := s.canonical(ctx, itemID, 0); err != nil || current.Manifest.State != model.StateActive {
		if err == nil && current.Manifest.State == model.StateClosed {
			for _, queued := range held {
				_ = s.deleteQueued(itemID, queued.MessageID)
			}
		}
		return false
	}
	if running, err := s.App.AgentRuntimeStatus(ctx, resolve(itemID)); err != nil || !running.Online {
		return false
	}
	if s.App.AgentBusy(ctx, itemID) {
		return false
	}
	next := held[0]
	sendCtx, done := s.actOnItself(ctx, itemID, queueClient, "follow-up", next.Origin)
	sendCtx = context.WithValue(sendCtx, dequeuingKey{}, true)
	r := &v1.SendMessageRequest{ItemId: itemID, Text: next.Text, Delivery: v1.Delivery_DELIVERY_PROMPT, ClientMessageId: next.MessageID, AwaitsReply: next.AwaitsReply}
	for _, image := range next.Images {
		r.Images = append(r.Images, &v1.Image{MimeType: image.MIMEType, Data: image.Data})
	}
	_, err = s.deliver(sendCtx, r)
	done(nil)
	if err == nil {
		_ = s.deleteQueued(itemID, next.MessageID)
		return true
	}
	var refused *driver.ControlRejectedError
	if agentBusy(err) || errors.Is(err, driver.ErrNotIdle) || errors.As(err, &refused) {
		// The agent started a turn meanwhile and refused it: it never had
		// it, and it waits for that turn's end.
		_ = s.Core.Database().ForgetAPIMessage(itemID, next.MessageID)
		return false
	}
	if connect.CodeOf(err) == connect.CodeAborted {
		// Handed to an agent that stopped before confirming it: it may have
		// reached it. Delivering it again could double it.
		fmt.Fprintf(os.Stderr, "wi: held follow-up %s to %s: %v; dropped, as its delivery is uncertain\n", next.MessageID, itemID, err)
		_ = s.deleteQueued(itemID, next.MessageID)
		return false
	}
	next.Attempts++
	if next.Attempts >= maxNoticeAttempts {
		fmt.Fprintf(os.Stderr, "wi: dropped held follow-up %s to %s after %d failed deliveries: %v\n", next.MessageID, itemID, next.Attempts, err)
		_ = s.deleteQueued(itemID, next.MessageID)
		return false
	}
	fmt.Fprintf(os.Stderr, "wi: deliver held follow-up %s to %s: %v; held again\n", next.MessageID, itemID, err)
	if s.putQueued(next) == nil {
		s.deliverQueuedLater(itemID, time.Duration(next.Attempts)*heldNoticeRetry)
	}
	return false
}

// deliverQueuedLater delivers itemID's held follow-ups after a while, in the
// background: once a start completes, or after a failed delivery.
func (s *Server) deliverQueuedLater(itemID string, after time.Duration) {
	if !s.startCallback() {
		return
	}
	go func() {
		defer s.callbacks.Done()
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(after):
		}
		ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
		defer cancel()
		s.deliverQueued(ctx, itemID)
	}()
}

// queuedMessages are the follow-ups held for itemID, as the API shows them.
func (s *Server) queuedMessages(itemID string) []*v1.QueuedMessage {
	held, err := s.queuedFor(itemID)
	if err != nil {
		return nil
	}
	var out []*v1.QueuedMessage
	for _, queued := range held {
		out = append(out, &v1.QueuedMessage{ClientMessageId: queued.MessageID, Text: queued.Text, Sender: queued.Origin.Actor, QueuedAt: timestamppb.New(queued.QueuedAt), Images: uint32(len(queued.Images))})
	}
	return out
}

// WithdrawMessage takes back a held follow-up. The interceptor holds the
// item's lock, so it cannot race with the follow-up's delivery.
func (s *Server) WithdrawMessage(ctx context.Context, req *connect.Request[v1.WithdrawMessageRequest]) (*connect.Response[v1.WithdrawMessageResponse], error) {
	r := req.Msg
	if r.ClientMessageId == "" {
		return nil, invalid("client_message_id is required")
	}
	queued, found, err := s.queuedMessage(r.ItemId, r.ClientMessageId)
	if err != nil {
		return nil, rpcError(err)
	}
	if !found {
		if _, taken, err := s.Core.Database().APIMessage(r.ItemId, r.ClientMessageId); err != nil {
			return nil, rpcError(err)
		} else if taken {
			return nil, precondition("the agent already took this message; it can no longer be withdrawn")
		}
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no message with this client_message_id is waiting for the agent"))
	}
	if err := s.deleteQueued(r.ItemId, queued.MessageID); err != nil {
		return nil, rpcError(err)
	}
	if err := s.App.Store.AppendEvent(ctx, r.ItemId, model.NewEventFrom(ctx, time.Now().UTC(), "message.withdrawn", map[string]any{"message_id": queued.MessageID, "sender": queued.Origin.Actor})); err != nil {
		return nil, partial(err, r.ItemId, "withdrew the message")
	}
	return response(&v1.WithdrawMessageResponse{}, nil)
}
