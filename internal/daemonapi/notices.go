package daemonapi

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// An agent's answer goes back to whoever asked. When an item's agent sends
// another a message, the turn that answers it ends with a notice to the
// sender: the reply, or the question the agent waits on. A delegation's
// owner hears of the turns it asked for, its first prompt included, as any
// item would. A person's own messages are answered where they asked, with no
// notice. The notice is a message from the answering item, so it arrives in
// the usual envelope; it waits for the asker's current turn rather than
// interrupting it, held by wi (see held_notices.go), and starts its agent
// when it is not running. No notice is
// sent for a turn the asker waits on with wi send --wait, the reply being
// that command's result, for a turn that answered a notice, which would
// bounce answers between agents, nor to a closed item.

// noticeClient is the control client notices are sent under when no client
// holds the owning item's control.
const noticeClient = "wi-notice"

// noticeExcerpt bounds how much of a reply a notice quotes.
const noticeExcerpt = 1500

// questionReasons are the runtime reasons that mean the agent waits on a
// question someone may answer.
var questionReasons = map[string]bool{"question_pending": true, "plan_approval_pending": true}

// noticed remembers, per item, that its current question was announced, so
// repeated status reports announce it once.
type noticed struct {
	mu        sync.Mutex
	questions map[string]bool
}

func (n *noticed) question(itemID string, asking bool) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.questions == nil {
		n.questions = map[string]bool{}
	}
	if !asking {
		delete(n.questions, itemID)
		return false
	}
	if n.questions[itemID] {
		return false
	}
	n.questions[itemID] = true
	return true
}

// observeRuntimeEvent turns a delegation's settled turn or new question into
// a notice to its owner. It schedules the work: the coordinator calls it
// while recording the event.
func (s *Server) observeRuntimeEvent(event coordinator.RuntimeSemanticEvent) {
	if event.Type == coordinator.EventRuntimeConnection && event.Connection == "" && s.startCallback() {
		go func() {
			defer s.callbacks.Done()
			s.captureMissed(event.WorkItemID)
		}()
		return
	}
	kind := ""
	switch {
	case event.Type == "agent.settled":
		s.notices.question(event.WorkItemID, false)
		kind = "settled"
		if event.Failed {
			kind = "failed"
		}
	case questionReasons[event.ReasonCode]:
		if !s.notices.question(event.WorkItemID, true) {
			return
		}
		kind = "question"
	default:
		return
	}
	if !s.startCallback() {
		return
	}
	go func() {
		defer s.callbacks.Done()
		ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
		defer cancel()
		_ = s.noticeOwner(ctx, event, kind)
		// An agent that settled may now read what was held for it.
		if kind != "question" {
			s.deliverHeldSoon(ctx, event.WorkItemID)
			s.deliverRequestsFrom(ctx, event.WorkItemID)
		}
	}()
}

// noticeOwner returns the answer of an agent's turn to whoever asked for
// it: the item whose message started it, its owner or another, gets a
// notice of the reply or question. A turn a person asked for, from the web,
// the command line or the agent's terminal, is answered to them where they
// asked: no item is noticed. Nor is one for a turn that answered a notice,
// which would bounce answers between agents.
func (s *Server) noticeOwner(ctx context.Context, event coordinator.RuntimeSemanticEvent, kind string) error {
	current, err := s.canonical(ctx, event.WorkItemID, 0)
	if err != nil {
		return err
	}
	answering := current.Manifest
	askerID := s.turnAsker(ctx, answering.ID, event.Timestamp)
	if askerID == "" || askerID == answering.ID {
		return nil
	}
	if kind == "settled" {
		// Every notice of the turn quotes its reply.
		s.awaitRelayedReply(ctx, answering)
	}
	// A turn one of the item's own delegations asked for is work towards
	// what the item's owner asked: the owner hears of it too, as of a turn
	// spent on a notice, besides the delegation that asked.
	if asker, err := s.canonical(ctx, askerID, 0); err == nil && asker.Manifest.Owner == model.ItemPrincipal(answering.ID) {
		if ownerID := model.PrincipalItem(answering.Owner); ownerID != "" && ownerID != askerID && kind != "question" {
			if err := s.deliverTurnNotice(ctx, ownerID, answering, kind, event.ID); err != nil {
				fmt.Fprintf(os.Stderr, "wi: notice %s's owner of its turn: %v\n", answering.ID, err)
			}
		}
	}
	// A closed item gets no notice; an owner that closed gave its
	// delegations back. Any other gets it, its agent started if it is not
	// running, as a message to it would.
	asker, err := s.canonical(ctx, askerID, 0)
	if err != nil || asker.Manifest.State == model.StateClosed {
		return err
	}
	if kind == "settled" && !answering.Delegated() {
		// The turn answered an item's agent, not the person whose item this
		// is: it does not wait for them as unread. Its conversation still
		// shows it, named as another item's agent's.
		_, _ = s.App.MarkRead(ctx, resolve(answering.ID))
	}
	if kind == "settled" {
		// The asker waits on this very turn: the reply is its result.
		if latest, found, err := s.Core.Database().LatestAPIMessage(answering.ID); err == nil && found && latest.AwaitsReply && latest.Sender == model.ItemPrincipal(askerID) {
			return nil
		}
	}
	return s.deliverTurnNotice(ctx, askerID, answering, kind, event.ID)
}

// deliverTurnNotice sends receiver a notice of answering's turn, or holds it
// while receiver's agent is busy, written once it settles. A closed receiver
// gets none.
func (s *Server) deliverTurnNotice(ctx context.Context, receiverID string, answering model.Manifest, kind, eventID string) error {
	if receiver, err := s.canonical(ctx, receiverID, 0); err != nil || receiver.Manifest.State == model.StateClosed {
		return err
	}
	if s.App.AgentBusy(ctx, receiverID) {
		if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(receiverID)); running.Online {
			if err := s.holdNotice(receiverID, answering.ID, kind, eventID); err != nil {
				return err
			}
			s.recheckHeld(ctx, receiverID)
			return nil
		}
	}
	if err := s.sendNotice(ctx, heldNotice{Receiver: receiverID, Sender: answering.ID, Kind: kind, EventID: eventID, Turns: 1}); err != nil {
		// The agent may have started a turn since it was seen idle: hold the
		// notice for its next settle rather than lose it.
		fmt.Fprintf(os.Stderr, "wi: notice to %s of %s's turn: %v; held\n", receiverID, answering.ID, err)
		if err := s.holdNotice(receiverID, answering.ID, kind, eventID); err != nil {
			return err
		}
		s.retryHeldSoon(receiverID, 0)
		return nil
	}
	return nil
}

// noticePrefix begins a notice's message ID.
const noticePrefix = "notice-"

// turnAsker is the item whose message the agent's turn answers that ended, or
// asked its question, at the time at: the sender of the last prompt in its
// conversation by then, if an item's agent sent it. A later prompt may be
// there already, and is the next turn's.
// Completions of background work are not prompts: they continue the turn
// that started the work. Nor are notices: a turn answering one continues
// the work asked before it, but is reported only to the item's owner, up the
// ownership tree, which has no cycles: agents never notify each other back
// and forth.
func (s *Server) turnAsker(ctx context.Context, itemID string, at time.Time) string {
	asker, throughNotice := s.lastAsker(ctx, itemID, at)
	if !throughNotice || asker == "" {
		return asker
	}
	if item, err := s.canonical(ctx, itemID, 0); err == nil && item.Manifest.Owner == model.ItemPrincipal(asker) {
		return asker
	}
	return ""
}

// lastAsker is the item that sent the last prompt by at that was not a notice, and
// whether notices came after it. A long turn fills whole pages of history
// with the agent's own steps, so it reads back page by page, up to
// maxAskerPages, until it finds a prompt.
func (s *Server) lastAsker(ctx context.Context, itemID string, at time.Time) (string, bool) {
	throughNotice := false
	request := &v1.GetHistoryRequest{ItemId: itemID}
	for page := 0; page < maxAskerPages; page++ {
		history, err := s.GetHistory(ctx, connect.NewRequest(request))
		if err != nil {
			return "", false
		}
		messages := history.Msg.Messages
		for i := len(messages) - 1; i >= 0; i-- {
			m := messages[i]
			if m.Role != v1.MessageRole_MESSAGE_ROLE_USER || m.Time != nil && m.Time.AsTime().After(at) {
				continue
			}
			var text strings.Builder
			for _, part := range m.Parts {
				text.WriteString(part.GetText())
			}
			if strings.HasPrefix(strings.TrimSpace(text.String()), "<task-notification>") {
				continue
			}
			if strings.HasPrefix(m.ClientMessageId, noticePrefix) {
				throughNotice = true
				continue
			}
			return model.PrincipalItem(m.Sender), throughNotice
		}
		if history.Msg.NextBefore == "" {
			break
		}
		// Stay on the branch the first page read.
		request = &v1.GetHistoryRequest{ItemId: itemID, LeafId: history.Msg.LeafId, Before: history.Msg.NextBefore}
	}
	return "", throughNotice
}

// maxAskerPages bounds how far back lastAsker reads a conversation for the
// prompt that started its turn.
const maxAskerPages = 50

// noticeText says what the delegation did, quoting its reply or question.
func (s *Server) noticeText(ctx context.Context, delegation model.Manifest, askerID, kind string) string {
	name := fmt.Sprintf("%q (%s)", delegation.Title, delegation.ID)
	if delegation.Owner == model.ItemPrincipal(askerID) {
		name = "your delegation " + name
	} else {
		name = "the item you messaged, " + name + ","
	}
	var b strings.Builder
	switch kind {
	case "question":
		reason := s.observation(ctx, delegation).GetAgentReason()
		fmt.Fprintf(&b, "wi notice: %s is waiting on a question", name)
		if reason != "" {
			fmt.Fprintf(&b, ": %s", reason)
		}
		fmt.Fprintf(&b, ".\nIts conversation shows the question; answer it with wi send %s, or ask your user.", delegation.ID)
	case "failed":
		reason := s.observation(ctx, delegation).GetAgentReason()
		fmt.Fprintf(&b, "wi notice: %s stopped with a problem", name)
		if reason != "" {
			fmt.Fprintf(&b, ": %s", reason)
		}
		fmt.Fprintf(&b, ".\nSee wi show %s; tell your user if you cannot resolve it.", delegation.ID)
	default:
		fmt.Fprintf(&b, "wi notice: %s finished its turn.", name)
		if reply := s.lastReply(ctx, delegation.ID); reply != "" {
			fmt.Fprintf(&b, " Its last reply:\n\n%s", reply)
		} else {
			b.WriteString(" It did not reply.")
		}
		if delegation.Owner == model.ItemPrincipal(askerID) {
			fmt.Fprintf(&b, "\n\nAnswer it with wi send %s. Once its work is done, merge it and close it yourself.", delegation.ID)
		} else {
			fmt.Fprintf(&b, "\n\nAnswer it with wi send %s if you need more; its next reply comes back the same way.", delegation.ID)
		}
	}
	return b.String()
}

// replyGrace bounds how long a relayed agent's settled turn may wait for its
// reply to reach the host's copy of its conversation.
const replyGrace = 10 * time.Second

// replyPoll is how often that copy is read again meanwhile.
const replyPoll = 200 * time.Millisecond

// awaitRelayedReply waits, within replyGrace, until the host's copy of a
// relayed agent's conversation holds the reply of the turn that settled. The
// copy follows the slot's apart from the agent's events: the relay brings it
// up to date before passing on the end of a turn, but only within a moment,
// and an agent may report its turn ended before writing the reply, as
// Claude's Stop hook may. Without the wait a notice would say the turn did
// not reply. A local agent's conversation is the host's own: it does not
// wait. A relayed turn that truly gave no reply is noticed replyGrace late.
func (s *Server) awaitRelayedReply(ctx context.Context, answering model.Manifest) {
	if claim := answering.Checkout.Claim; claim == nil || !claim.Placement.Relayed() {
		return
	}
	deadline := time.NewTimer(replyGrace)
	defer deadline.Stop()
	for s.lastReply(ctx, answering.ID) == "" {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-time.After(replyPoll):
		}
	}
}

// lastReply is the text of the agent's last reply, shortened.
func (s *Server) lastReply(ctx context.Context, itemID string) string {
	history, err := s.GetHistory(ctx, connect.NewRequest(&v1.GetHistoryRequest{ItemId: itemID}))
	if err != nil {
		return ""
	}
	messages := history.Msg.Messages
	for i := len(messages) - 1; i >= 0; i-- {
		// The reply is the turn's own: an earlier turn's is not quoted.
		// Reports of background work continue the turn.
		if messages[i].Role == v1.MessageRole_MESSAGE_ROLE_USER && !strings.HasPrefix(strings.TrimSpace(messageTextOf(messages[i])), "<task-notification>") {
			return ""
		}
		if messages[i].Role != v1.MessageRole_MESSAGE_ROLE_ASSISTANT {
			continue
		}
		var parts []string
		for _, part := range messages[i].Parts {
			if text := strings.TrimSpace(part.GetText()); text != "" {
				parts = append(parts, text)
			}
		}
		if text := strings.Join(parts, "\n"); text != "" {
			if len(text) > noticeExcerpt {
				cut := noticeExcerpt
				for cut > 0 && !utf8RuneStart(text[cut]) {
					cut--
				}
				text = text[:cut] + "…"
			}
			return text
		}
	}
	return ""
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// messageTextOf joins a message's text parts.
func messageTextOf(m *v1.ConversationMessage) string {
	var b strings.Builder
	for _, part := range m.Parts {
		b.WriteString(part.GetText())
	}
	return b.String()
}

// noticeTakeover tells an item's agent that an item it owned has another
// owner now, so that it stops following it up. Ownership was all its access
// to that item, so the notice says it has none left. A running agent is told;
// one that is not running sees the change when it next looks.
func (s *Server) noticeTakeover(ctx context.Context, taken model.Manifest, from, to string) {
	formerID := model.PrincipalItem(from)
	if formerID == "" || from == to {
		return
	}
	former, err := s.canonical(ctx, formerID, 0)
	if err != nil || former.Manifest.State == model.StateClosed {
		return
	}
	if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(formerID)); !running.Online {
		return
	}
	who := "Your user took it over"
	if newID := model.PrincipalItem(to); newID != "" {
		who = "It was handed to item " + newID
		if owner, err := s.canonical(ctx, newID, 0); err == nil {
			who += fmt.Sprintf(" (%q)", owner.Manifest.Title)
		}
	}
	text := fmt.Sprintf("wi notice: item %s (%q), which you delegated, is no longer yours. %s. You no longer follow it up: do not merge, close or manage it, and expect no notices from it. Owning it was your access to it: you keep only what your user granted.", taken.ID, taken.Title, who)
	origin := model.ActingOrigin(ctx)
	origin.Cause = "notice:owner"
	noticeCtx, done := s.actOnItself(ctx, formerID, noticeClient, "notice", origin)
	delivery := v1.Delivery_DELIVERY_PROMPT
	if s.App.AgentBusy(noticeCtx, formerID) {
		delivery = v1.Delivery_DELIVERY_FOLLOW_UP
	}
	unlock := s.lock(formerID)
	sent, err := s.SendMessage(noticeCtx, connect.NewRequest(&v1.SendMessageRequest{ItemId: formerID, Text: text, Delivery: delivery, ClientMessageId: noticePrefix + "owner-" + taken.ID + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)}))
	unlock()
	var job *v1.Job
	if err == nil {
		job = sent.Msg.Job
	}
	done(job)
}
