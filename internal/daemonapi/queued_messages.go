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
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/proto"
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
// The message a start is for is held here too, before the start begins, and
// taken out once the agent has it. A start that fails, or a daemon that stops
// meanwhile, leaves it held: the item shows it, and it is delivered once the
// agent runs, however it was started.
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
	// Attempts counts failed deliveries to runtime RuntimeID. After
	// maxNoticeAttempts the message is not tried again on that runtime; it
	// stays held for the next one.
	Attempts  int    `json:"attempts,omitempty"`
	RuntimeID string `json:"runtime_id,omitempty"`
}

// stuck reports a message not to be tried again on runtimeID.
func (q queuedMessage) stuck(runtimeID string) bool {
	return q.RuntimeID == runtimeID && q.Attempts >= maxNoticeAttempts
}

// nextQueued is the oldest message to try on runtimeID. own, when set, is
// tried even when it is stuck: a start asks for it again.
func nextQueued(held []queuedMessage, runtimeID, own string) (queuedMessage, bool) {
	for _, queued := range held {
		if !queued.stuck(runtimeID) || queued.MessageID == own {
			return queued, true
		}
	}
	return queuedMessage{}, false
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
	running, err := s.App.AgentRuntimeStatus(ctx, resolve(itemID))
	if err != nil || !running.Online {
		return false
	}
	if s.App.AgentBusy(ctx, itemID) {
		return false
	}
	// Not listening yet is no failed delivery.
	if !s.App.AgentTakesPrompts(itemID, running.Runtime) {
		return false
	}
	next, found := nextQueued(held, running.Runtime.ID, "")
	if !found {
		return false
	}
	if err := s.handOver(ctx, next, running.Runtime.ID); err != nil {
		if queued, found, readErr := s.queuedMessage(itemID, next.MessageID); readErr == nil && found && queued.Attempts > 0 && !queued.stuck(running.Runtime.ID) {
			s.deliverQueuedLater(itemID, time.Duration(queued.Attempts)*heldNoticeRetry)
		}
		return false
	}
	return true
}

// handOver gives a held message to the running agent as a prompt, as its
// sender, and stops holding it once the agent has it, or may have it. The
// caller holds the item's lock.
func (s *Server) handOver(ctx context.Context, next queuedMessage, runtimeID string) error {
	sendCtx, done := s.actOnItself(ctx, next.ItemID, queueClient, "follow-up", next.Origin)
	defer done(nil)
	return s.handOverAs(sendCtx, next, runtimeID)
}

// handOverAs is handOver with the identity ctx carries.
func (s *Server) handOverAs(ctx context.Context, next queuedMessage, runtimeID string) error {
	ctx = context.WithValue(ctx, dequeuingKey{}, true)
	if err := s.forgetUnsent(next.ItemID, next.MessageID, runtimeID); err != nil {
		return err
	}
	r := &v1.SendMessageRequest{ItemId: next.ItemID, Text: next.Text, Delivery: v1.Delivery_DELIVERY_PROMPT, ClientMessageId: next.MessageID, AwaitsReply: next.AwaitsReply}
	for _, image := range next.Images {
		r.Images = append(r.Images, &v1.Image{MimeType: image.MIMEType, Data: image.Data})
	}
	_, err := s.deliver(ctx, r)
	if err == nil {
		_ = s.deleteQueued(next.ItemID, next.MessageID)
		return nil
	}
	var refused *driver.ControlRejectedError
	if turnRefused(err) || errors.As(err, &refused) {
		// The agent started a turn meanwhile and refused it: it never had
		// it, and it waits for that turn's end.
		_ = s.Core.Database().ForgetAPIMessage(next.ItemID, next.MessageID)
		return err
	}
	outcome := s.deliveryState(next.ItemID, next.MessageID)
	switch {
	case connect.CodeOf(err) == connect.CodeAborted || outcome == "uncertain" || outcome == "cancelled":
		// Handed to an agent that stopped before confirming it: it may have
		// reached it. Delivering it again could double it.
		fmt.Fprintf(os.Stderr, "wi: held message %s to %s: %v; dropped, as its delivery is uncertain\n", next.MessageID, next.ItemID, err)
		_ = s.deleteQueued(next.ItemID, next.MessageID)
		return err
	case connect.CodeOf(err) == connect.CodePermissionDenied:
		// Its sender may not send it.
		_ = s.deleteQueued(next.ItemID, next.MessageID)
		return err
	case outcome == "not_sent":
		// The agent never had it, and this runtime does not take the same
		// message twice: it waits for the next one. Its receipt stays until
		// then, so that a retry is told what happened.
		next.Attempts = maxNoticeAttempts
	case next.RuntimeID != runtimeID:
		next.Attempts = 1
	default:
		next.Attempts++
	}
	next.RuntimeID = runtimeID
	fmt.Fprintf(os.Stderr, "wi: deliver held message %s to %s: %v; held again\n", next.MessageID, next.ItemID, err)
	_ = s.putQueued(next)
	return err
}

// turnRefused reports a prompt refused because the agent was at work.
func turnRefused(err error) bool { return agentBusy(err) || errors.Is(err, driver.ErrNotIdle) }

// forgetUnsent removes the receipt of a message another runtime than
// runtimeID reported as not sent, which would refuse it to this one.
func (s *Server) forgetUnsent(itemID, messageID, runtimeID string) error {
	receipt, found, err := s.Core.Database().APIMessage(itemID, messageID)
	if err != nil || !found || receipt.RuntimeID == runtimeID || s.deliveryState(itemID, messageID) != "not_sent" {
		return err
	}
	return s.Core.Database().ForgetAPIMessage(itemID, messageID)
}

// deliveryState is what the agent reported of a message handed to it, ""
// when it reported nothing.
func (s *Server) deliveryState(itemID, messageID string) string {
	receipt, found, err := s.Core.Database().APIMessage(itemID, messageID)
	if err != nil || !found {
		return ""
	}
	value, err := s.Core.Database().CommandDelivery(itemID, receipt.RuntimeID, messageCommandID(itemID, messageID))
	if err != nil {
		return ""
	}
	return value.State
}

// holdStart holds the message a start is for, before the start begins. One
// already held under its ID, by a start that failed, is kept as it is. The
// caller holds the item's lock.
func (s *Server) holdStart(ctx context.Context, r *v1.SendMessageRequest) error {
	held, err := s.queuedFor(r.ItemId)
	if err != nil {
		return err
	}
	if _, found, err := s.queuedMessage(r.ItemId, r.ClientMessageId); err != nil || found {
		return err
	}
	s.grantMentioned(ctx, r.ItemId, r.Text)
	return s.queueMessage(ctx, r, held)
}

// prefaceStart puts a notice before the message a start is for, or makes it
// the message of a start that has none. The caller holds the item's lock.
func (s *Server) prefaceStart(ctx context.Context, message *v1.SendMessageRequest, notice string) error {
	queued, found, err := s.queuedMessage(message.ItemId, message.ClientMessageId)
	if err != nil {
		return err
	}
	if found {
		queued.Text = notice + "\n\n" + queued.Text
		return s.putQueued(queued)
	}
	only := proto.Clone(message).(*v1.SendMessageRequest)
	only.Text = notice + "\n\n" + message.Text
	return s.holdStart(ctx, only)
}

// deliverStart gives a starting agent the oldest message held for it, which
// is the start's own, messageID, unless an earlier start left one. The start's
// own then follows it, as a follow-up does. It waits until deadline for the
// agent to take prompts and be idle: a new agent is busy, or not yet observed,
// while it starts. The caller holds the item's lock.
func (s *Server) deliverStart(ctx context.Context, j *jobRun, itemID, messageID string, deadline time.Time) error {
	// Started is not yet listening: wait until the agent takes prompts.
	j.phase("waiting for the agent")
	runtime, err := s.App.Store.LoadAgentRuntime(itemID)
	if err != nil {
		return err
	}
	if runtime == nil {
		return precondition("agent is not running")
	}
	if err := s.App.WaitForAgentPrompts(ctx, itemID, runtime, time.Until(deadline)); err != nil {
		if errors.Is(err, app.ErrNoStartupPrompts) {
			// Its task is typed in its own interface: held, the message
			// would repeat it later.
			_ = s.deleteQueued(itemID, messageID)
		}
		return err
	}
	for {
		j.phase("waiting for the agent")
		s.waitAgentIdle(ctx, itemID, time.Until(deadline))
		held, err := s.queuedFor(itemID)
		if err != nil {
			return err
		}
		next, found := nextQueued(held, runtime.ID, messageID)
		if !found {
			return nil
		}
		j.phase("delivering startup message")
		own := next.MessageID == messageID
		if own {
			err = s.handOverAs(ctx, next, runtime.ID)
		} else {
			err = s.handOver(ctx, next, runtime.ID)
		}
		if err == nil && !own {
			j.change(func(v *v1.Job) {
				v.Warnings = append(v.Warnings, "an earlier message that had not reached the agent was delivered first; this one follows when its turn ends")
			})
		}
		// An observation from before the start can look idle a moment too
		// early, so a prompt refused as busy waits again.
		if err == nil || own && !turnRefused(err) || !time.Now().Before(deadline) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// startFailed ends a start that failed with err after completed steps. Its
// message, if the agent did not get it, stays held, and the outcome says so.
// Cancelling the start's job takes the message back with it; a daemon that
// stops does not.
func (s *Server) startFailed(ctx context.Context, err error, itemID, messageID string, completed ...string) error {
	if queued, found, readErr := s.queuedMessage(itemID, messageID); readErr == nil && found {
		switch {
		case ctx.Err() != nil && s.ctx.Err() == nil:
			_ = s.deleteQueued(itemID, messageID)
		case queued.stuck(queued.RuntimeID):
			completed = append(completed, "kept the message for the agent's next start; restart the agent to deliver it, or withdraw it before sending it again")
		default:
			completed = append(completed, "kept the message, which the agent gets once it runs")
		}
	}
	return partial(err, itemID, completed...)
}

// deliverQueuedOnStart delivers itemID's held messages once its agent, just
// started, takes prompts and is idle. It waits longer than the start does, for
// an agent that comes up after its start gave up on it.
func (s *Server) deliverQueuedOnStart(itemID string) {
	if held, err := s.queuedFor(itemID); err != nil || len(held) == 0 || !s.startCallback() {
		return
	}
	go func() {
		defer s.callbacks.Done()
		wait := 2 * s.App.AgentStartTimeout()
		ctx, cancel := context.WithTimeout(s.ctx, wait+time.Minute)
		defer cancel()
		deadline := time.Now().Add(wait)
		runtime, err := s.App.Store.LoadAgentRuntime(itemID)
		if err != nil || runtime == nil || s.App.WaitForAgentPrompts(ctx, itemID, runtime, time.Until(deadline)) != nil {
			return
		}
		for {
			s.waitAgentIdle(ctx, itemID, time.Until(deadline))
			if s.deliverQueued(ctx, itemID) || !time.Now().Before(deadline) {
				return
			}
			// As in deliverStart, the agent can look idle a moment too
			// early. A delivery that failed has its own retry.
			held, err := s.queuedFor(itemID)
			next, found := nextQueued(held, runtime.ID, "")
			if err != nil || !found || next.RuntimeID == runtime.ID && next.Attempts > 0 {
				return
			}
			if running, err := s.App.AgentRuntimeStatus(ctx, resolve(itemID)); err != nil || !running.Online || running.Runtime.ID != runtime.ID {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
		}
	}()
}

// deliverQueuedLater delivers itemID's held messages after a while, in the
// background, after a failed delivery.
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
