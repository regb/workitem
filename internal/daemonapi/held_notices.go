package daemonapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// A notice for a busy agent is held, not queued in its agent: once there,
// it could not be taken back. It waits until the receiving agent settles,
// and is then written from what is true at that moment: one notice per
// answering item, the newest, saying how many turns it covers, and none for
// an item that closed meanwhile. Held notices are coordinator records, so a
// daemon restart keeps them.

// heldNoticesProjection records held notices by receiver and sender.
const heldNoticesProjection = "held_notices"

// heldNoticeSweep is how often held notices are checked for an agent that
// settled, stopped or was lost without an event that delivers them.
var heldNoticeSweep = 30 * time.Second

type heldNotice struct {
	Receiver string    `json:"receiver"`
	Sender   string    `json:"sender"`
	Kind     string    `json:"kind"`
	EventID  string    `json:"event_id"`
	Turns    int       `json:"turns"`
	HeldAt   time.Time `json:"held_at"`
	// Text, when set, is the notice as written when it was held: a refused
	// request, whose news is not the item's latest turn.
	Text      string `json:"text,omitempty"`
	RequestID string `json:"request_id,omitempty"`
	// For, when set, is the person who did what a fact notice reports. The
	// notice itself is wi's, never written in their name.
	For string `json:"for,omitempty"`
	// Start permits a request_changes verdict to wake its stopped author.
	Start bool `json:"start,omitempty"`
	// followUp queues the notice behind a prompt delivered just before it,
	// whose turn the agent's observed status may not show yet.
	followUp bool
	// Attempts counts failed deliveries. After maxNoticeAttempts the sweep
	// tries the notice again only from RetryAt.
	Attempts int       `json:"attempts,omitempty"`
	RetryAt  time.Time `json:"retry_at,omitzero"`
}

func heldKey(receiver, sender string) string { return receiver + "/" + sender }

// key is where a notice is held: one per receiver and sender, and a refused
// request apart from turn notices.
func (n heldNotice) key() string {
	if n.Kind == "access" || n.Kind == "merge_request" || n.Kind == "merge_conflict" || n.Kind == "slot_behind" || n.Kind == app.SlotNoticeLost || factNotice(n.Kind) {
		return heldKey(n.Receiver, n.Sender) + "/" + n.Kind
	}
	return heldKey(n.Receiver, n.Sender)
}

// holdNotice records a notice for receiver, replacing an earlier one from
// the same sender and counting the turns it now covers.
func (s *Server) holdNotice(receiver, sender, kind, eventID string) error {
	s.notices.mu.Lock()
	defer s.notices.mu.Unlock()
	database := s.Core.Database()
	held := heldNotice{Receiver: receiver, Sender: sender}
	if _, err := database.ReadProjection(heldNoticesProjection, heldKey(receiver, sender), &held); err != nil {
		return err
	}
	held.Kind, held.EventID, held.HeldAt = kind, eventID, time.Now().UTC()
	held.Attempts, held.RetryAt = 0, time.Time{}
	if kind == "settled" || kind == "failed" {
		held.Turns++
	}
	value, err := json.Marshal(held)
	if err != nil {
		return err
	}
	return database.UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: heldKey(receiver, sender), Value: value}})
}

// heldFor lists the notices held for receiver, or for every receiver when
// it is empty, oldest first.
func (s *Server) heldFor(receiver string) ([]heldNotice, error) {
	raw, err := s.Core.Database().ListProjection(heldNoticesProjection)
	if err != nil {
		return nil, err
	}
	var out []heldNotice
	for _, value := range raw {
		var held heldNotice
		if json.Unmarshal(value, &held) != nil || (receiver != "" && held.Receiver != receiver) {
			continue
		}
		out = append(out, held)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HeldAt.Before(out[j].HeldAt) })
	return out, nil
}

// deliverHeld sends receiver's held notices once its agent is not busy:
// the first as a prompt, the others to follow it, each written now.
func (s *Server) deliverHeld(ctx context.Context, receiver string) {
	s.deliverHeldAfter(ctx, receiver, false)
}

// deliverSettled delivers what waits for receiver's agent to settle: a
// follow-up a person or an agent sent while it worked comes first, and
// notices then follow it. Its callers hold no item's lock.
func (s *Server) deliverSettled(ctx context.Context, receiver string) {
	s.deliverHeldAfter(ctx, receiver, s.deliverQueued(ctx, receiver))
}

// deliverHeldAfter delivers receiver's held notices; sent says a prompt was
// just delivered, which they then follow.
func (s *Server) deliverHeldAfter(ctx context.Context, receiver string, sent bool) {
	if !sent && s.App.AgentBusy(ctx, receiver) {
		if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(receiver)); running.Online {
			return
		}
	}
	held, err := s.heldFor(receiver)
	if err != nil || len(held) == 0 {
		return
	}
	for _, notice := range held {
		// A merge request waits for its requesting turn as well as the
		// receiver's. Delivering it earlier invites a merge that must fail.
		if notice.Kind == "merge_request" && s.App.AgentBusy(ctx, notice.Sender) {
			continue
		}
		// What became of a slot is told to an agent that goes on in another,
		// and is no reason to start one.
		if notice.Kind == app.SlotNoticeLost {
			if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(receiver)); !running.Online {
				continue
			}
		}
		// Taken, not only deleted: two deliveries at once (a settle and the
		// recheck of a notice held just then) send each notice once.
		current, taken, err := s.takeHeld(notice.key())
		if err != nil {
			return
		}
		if !taken {
			continue
		}
		notice = current
		// The first notice starts a turn; the others follow it, even
		// before the agent is observed busy.
		notice.followUp = sent
		if err := s.sendNotice(ctx, notice); err != nil {
			// A notice that could not be delivered is held again, for the
			// next settle or sweep, rather than lost.
			s.rehold(notice, err)
			continue
		}
		sent = true
	}
}

// takeHeld removes the notice held under key and returns it, if one is.
func (s *Server) takeHeld(key string) (heldNotice, bool, error) {
	s.notices.mu.Lock()
	defer s.notices.mu.Unlock()
	database := s.Core.Database()
	var held heldNotice
	found, err := database.ReadProjection(heldNoticesProjection, key, &held)
	if err != nil || !found {
		return heldNotice{}, false, err
	}
	if err := database.UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: key, Delete: true}}); err != nil {
		return heldNotice{}, false, err
	}
	return held, true, nil
}

// recheckHeld delivers what was just held for receiver if its agent settled
// meanwhile. A notice is held when its receiver is seen busy; if the
// receiver's turn ends before the notice is written, the settle that
// delivers held notices finds nothing, and without this check the notice
// would wait for the receiver's next turn or the sweep.
func (s *Server) recheckHeld(ctx context.Context, receiver string) {
	s.deliverHeld(ctx, receiver)
}

// deleteHeld removes a held notice.
func (s *Server) deleteHeld(notice heldNotice) error {
	return s.Core.Database().UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: notice.key(), Delete: true}})
}

// maxNoticeAttempts is how often a delivery that fails is soon tried again.
// A notice is then still held, and tried at each settle of its receiver and,
// ever less often, by the sweep.
const maxNoticeAttempts = 5

// maxNoticeWait is the longest the sweep leaves a failing notice, and
// maxNoticeAge how long one is held at all.
const (
	maxNoticeWait = 10 * time.Minute
	maxNoticeAge  = 24 * time.Hour
)

// rehold keeps a notice whose delivery failed with cause, unless one from
// the same sender is held meanwhile: that one is newer.
func (s *Server) rehold(notice heldNotice, cause error) {
	now := time.Now().UTC()
	if notice.HeldAt.IsZero() {
		notice.HeldAt = now
	}
	// An agent at work is no failure: the notice waits for its turn to end.
	if !turnRefused(cause) {
		notice.Attempts++
		if now.Sub(notice.HeldAt) >= maxNoticeAge {
			fmt.Fprintf(os.Stderr, "wi: dropped notice from %s to %s after %d failed deliveries: %v\n", notice.Sender, notice.Receiver, notice.Attempts, cause)
			return
		}
		if notice.Attempts <= maxNoticeAttempts {
			fmt.Fprintf(os.Stderr, "wi: deliver held notice from %s to %s: %v; held again\n", notice.Sender, notice.Receiver, cause)
		} else {
			notice.RetryAt = now.Add(min(time.Duration(notice.Attempts-maxNoticeAttempts)*time.Minute, maxNoticeWait))
		}
	}
	s.notices.mu.Lock()
	defer s.notices.mu.Unlock()
	database := s.Core.Database()
	var newer heldNotice
	if found, err := database.ReadProjection(heldNoticesProjection, notice.key(), &newer); err == nil && found {
		// The newer one speaks for the turns of this one too.
		if notice.Kind == "settled" || notice.Kind == "failed" {
			newer.Turns += notice.Turns
			if value, err := json.Marshal(newer); err == nil {
				_ = database.UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: notice.key(), Value: value}})
			}
		}
		return
	}
	notice.followUp = false
	value, err := json.Marshal(notice)
	if err != nil {
		return
	}
	if database.UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: notice.key(), Value: value}}) == nil && !turnRefused(cause) && notice.Attempts < maxNoticeAttempts {
		s.retryHeldSoon(notice.Receiver, notice.Attempts)
	}
}

// noticeMessageID is the message ID to send notice under: the same as
// before, so that it arrives once, unless what was sent under it never
// arrived and never will, being reported as not sent or handed to a runtime
// that is gone. A receipt refuses that ID for good.
func (s *Server) noticeMessageID(ctx context.Context, notice heldNotice) (string, error) {
	runtimeID := ""
	if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(notice.Receiver)); running.Online && running.Runtime != nil {
		runtimeID = running.Runtime.ID
	}
	base := noticePrefix + notice.EventID
	for id, n := base, 2; ; id, n = fmt.Sprintf("%s-%d", base, n), n+1 {
		// One a failed start left is delivered by the next start.
		if _, queued, err := s.queuedMessage(notice.Receiver, id); err != nil || queued {
			return id, err
		}
		receipt, found, err := s.Core.Database().APIMessage(notice.Receiver, id)
		if err != nil || !found {
			return id, err
		}
		if done, _ := s.messageReceiptResult(receipt); done {
			return id, nil
		}
		if receipt.RuntimeID == runtimeID && s.deliveryState(notice.Receiver, id) != "not_sent" {
			return id, nil
		}
	}
}

// heldNoticeRetry, times a notice's failed attempts, is how soon a notice
// held after a failed delivery is tried again. A transient failure, such as
// a runtime socket dial timing out under load, would otherwise leave an idle
// agent without it until the next sweep.
var heldNoticeRetry = time.Second

// retryHeldSoon tries receiver's held notices again shortly. Attempts are
// bounded by rehold.
func (s *Server) retryHeldSoon(receiver string, attempts int) {
	s.callbackMu.Lock()
	if s.callbacksClosed {
		s.callbackMu.Unlock()
		return
	}
	s.callbacks.Add(1)
	s.callbackMu.Unlock()
	go func() {
		defer s.callbacks.Done()
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(time.Duration(attempts+1) * heldNoticeRetry):
		}
		ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
		defer cancel()
		s.deliverHeld(ctx, receiver)
	}()
}

// deliverHeldSoon delivers what is held for an agent that just settled,
// allowing its observed status a moment to catch up; the sweep covers the
// rest.
func (s *Server) deliverHeldSoon(ctx context.Context, receiver string) {
	// The agent is seen settled before what is held is read: a notice held
	// while it still looked busy is then either read here or delivered by
	// its holder's recheck (recheckHeld), which follows the write.
	for range 20 {
		if !s.App.AgentBusy(ctx, receiver) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	s.deliverSettled(ctx, receiver)
}

// sendNotice writes and sends one notice, unless its sender or receiver
// closed.
func (s *Server) sendNotice(ctx context.Context, notice heldNotice) error {
	answering, err := s.canonical(ctx, notice.Sender, 0)
	if err != nil || answering.Manifest.State == model.StateClosed {
		return nil
	}
	receiver, err := s.canonical(ctx, notice.Receiver, 0)
	if err != nil || receiver.Manifest.State == model.StateClosed {
		return nil
	}
	text := notice.Text
	if factNotice(notice.Kind) && !notice.Start {
		// Only a request_changes verdict to its author may start an agent.
		if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(notice.Receiver)); !running.Online {
			return nil
		}
	}
	if notice.Kind == "merge_conflict" {
		request, err := s.App.OutstandingMergeRequest(ctx, resolve(notice.Receiver))
		if err != nil || request == nil || request.ID != notice.RequestID || !request.Conflicting {
			return err
		}
	}
	if notice.Kind == "merge_request" {
		request, err := s.App.OutstandingMergeRequest(ctx, resolve(notice.Sender))
		if err != nil || request == nil || request.ID != notice.RequestID || request.Outdated || request.Conflicting {
			return err
		}
		text = fmt.Sprintf("wi notice: your delegation %q (%s) requests merging %s into %s. Review it and merge with wi merge --item %s. The request supplies its revision, target, message and merge mode.", answering.Manifest.Title, notice.Sender, request.Revision, request.Target.Branch, notice.Sender)
	}
	if text == "" {
		text = s.noticeText(ctx, answering.Manifest, notice.Receiver, notice.Kind)
	}
	if notice.Turns > 1 {
		text = strings.Replace(text, "wi notice: ", fmt.Sprintf("wi notice (the latest of %d turns): ", notice.Turns), 1)
	}
	origin := model.Origin{Actor: model.ItemPrincipal(notice.Sender), Cause: "notice:" + notice.Kind}
	origin.For = notice.For
	ctx, done := s.actOnItself(ctx, notice.Receiver, noticeClient, "notice", origin)
	delivery := v1.Delivery_DELIVERY_PROMPT
	if notice.followUp || s.App.AgentBusy(ctx, notice.Receiver) {
		delivery = v1.Delivery_DELIVERY_FOLLOW_UP
	}
	unlock := s.lock(notice.Receiver)
	if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(notice.Receiver)); !running.Online {
		// Recheck under the item lock: a stop between the earlier check
		// and delivery must not turn a running-only fact into a startup.
		if factNotice(notice.Kind) && !notice.Start {
			unlock()
			done(nil)
			return nil
		}
		delivery = v1.Delivery_DELIVERY_UNSPECIFIED
	}
	messageID, err := s.noticeMessageID(ctx, notice)
	if err != nil {
		unlock()
		done(nil)
		return err
	}
	sent, err := s.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{ItemId: notice.Receiver, Text: text, Delivery: delivery, ClientMessageId: messageID, StartMode: v1.AgentMode_AGENT_MODE_HEADLESS}))
	unlock()
	var job *v1.Job
	if err == nil {
		job = sent.Msg.Job
	}
	done(job)
	return err
}

// heldNoticeLoop delivers held notices no settled turn delivered: for an
// agent that stopped, or after a restart.
func (s *Server) heldNoticeLoop() {
	defer s.callbacks.Done()
	ticker := time.NewTicker(heldNoticeSweep)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			held, err := s.heldFor("")
			if err != nil {
				continue
			}
			seen := map[string]bool{}
			// Follow-ups held for an agent whose settle was missed, or
			// that started again.
			if queued, err := s.queuedFor(""); err == nil {
				for _, message := range queued {
					if seen[message.ItemID] {
						continue
					}
					seen[message.ItemID] = true
					ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
					s.deliverSettled(ctx, message.ItemID)
					cancel()
				}
			}
			for _, notice := range held {
				if seen[notice.Receiver] || time.Now().Before(notice.RetryAt) {
					continue
				}
				seen[notice.Receiver] = true
				ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
				s.deliverHeld(ctx, notice.Receiver)
				cancel()
			}
		}
	}
}

// noticeRefusal tells a delegation's owner that it was refused access on an
// item: with the command that grants it when the owner may, as a person
// would, and otherwise that only its user can. It waits, as any notice, for
// the owner's turn to end.
func (s *Server) noticeRefusal(ctx context.Context, subject, itemID string, needed model.AccessLevel) {
	delegation, err := s.canonical(ctx, model.PrincipalItem(subject), 0)
	if err != nil || !delegation.Manifest.Delegated() {
		return
	}
	ownerID := model.PrincipalItem(delegation.Manifest.Owner)
	target := itemID
	if item, err := s.canonical(ctx, itemID, 0); err == nil {
		target = fmt.Sprintf("%q (%s)", item.Manifest.Title, itemID)
	}
	text := fmt.Sprintf("wi notice: your delegation %q (%s) was refused %s access to item %s.\n", delegation.Manifest.Title, delegation.Manifest.ID, needed, target)
	if s.agentMayGrantLevel(ctx, ownerID, subject, itemID, needed) {
		text += fmt.Sprintf("You decide for the items you delegated, as your user does for theirs: if it should have it, grant it with wi access grant --item %s --on %s --level %s --for %s (without --for it lasts until revoked or either item closes), then tell it; otherwise tell it how to do without.", delegation.Manifest.ID, itemID, needed, suggestedGrantFor)
	} else {
		text += "Only your user can grant that for you: granting write or above requires manage on the target; view and message may be passed to your delegations only when you hold that level. Tell your user if it is needed, or tell your delegation how to do without."
	}
	s.deliverAccessNotice(ctx, subject, ownerID, delegation.Manifest.ID, text)
}

// noticeTargetRefusal gives the owner an actionable branch/profile refusal,
// without pretending it is an item-only public access request.
func (s *Server) noticeTargetRefusal(ctx context.Context, subject string, target model.AccessTarget, needed model.AccessLevel, hint string) {
	delegation, err := s.canonical(ctx, model.PrincipalItem(subject), 0)
	if err != nil || !delegation.Manifest.Delegated() {
		return
	}
	ownerID := model.PrincipalItem(delegation.Manifest.Owner)
	text := fmt.Sprintf("wi notice: your delegation %q (%s) was refused %s access to %s %q in repository %q%s. Tell your user if it is needed, or tell your delegation how to do without.", delegation.Manifest.Title, delegation.Manifest.ID, needed, target.Kind, target.ID, target.RepositoryID, hint)
	s.deliverAccessNotice(ctx, subject, ownerID, delegation.Manifest.ID, text)
}

func (s *Server) deliverAccessNotice(ctx context.Context, subject, ownerID, sender, text string) {
	notice := heldNotice{Receiver: ownerID, Sender: sender, Kind: "access", EventID: "access-" + id(), Turns: 1, Text: text, HeldAt: time.Now().UTC()}
	if owner, err := s.canonical(ctx, ownerID, 0); err != nil || owner.Manifest.State == model.StateClosed {
		return
	}
	if s.App.AgentBusy(ctx, ownerID) {
		if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(ownerID)); running.Online {
			value, err := json.Marshal(notice)
			if err == nil && s.Core.Database().UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: notice.key(), Value: value}}) == nil {
				s.recheckHeld(ctx, ownerID)
			}
			return
		}
	}
	if err := s.sendNotice(ctx, notice); err != nil {
		fmt.Fprintf(os.Stderr, "wi: notice refusal of %s to %s: %v; held\n", subject, ownerID, err)
		s.rehold(notice, err)
	}
}
