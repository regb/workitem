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
}

func heldKey(receiver, sender string) string { return receiver + "/" + sender }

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
	if s.App.AgentBusy(ctx, receiver) {
		if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(receiver)); running.Online {
			return
		}
	}
	held, err := s.heldFor(receiver)
	if err != nil || len(held) == 0 {
		return
	}
	for _, notice := range held {
		if err := s.Core.Database().UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: heldKey(notice.Receiver, notice.Sender), Delete: true}}); err != nil {
			return
		}
		if err := s.sendNotice(ctx, notice); err != nil {
			fmt.Fprintf(os.Stderr, "wi: deliver held notice from %s to %s: %v\n", notice.Sender, notice.Receiver, err)
		}
	}
}

// deliverHeldSoon delivers what is held for an agent that just settled,
// allowing its observed status a moment to catch up; the sweep covers the
// rest.
func (s *Server) deliverHeldSoon(ctx context.Context, receiver string) {
	if held, err := s.heldFor(receiver); err != nil || len(held) == 0 {
		return
	}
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
	s.deliverHeld(ctx, receiver)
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
	text := s.noticeText(ctx, answering.Manifest, notice.Receiver, notice.Kind)
	if notice.Turns > 1 {
		text = strings.Replace(text, "wi notice: ", fmt.Sprintf("wi notice (the latest of %d turns): ", notice.Turns), 1)
	}
	origin := model.Origin{Actor: model.ItemPrincipal(notice.Sender), Cause: "notice:" + notice.Kind}
	ctx, done := s.actOnItself(ctx, notice.Receiver, noticeClient, "notice", origin)
	delivery := v1.Delivery_DELIVERY_PROMPT
	if s.App.AgentBusy(ctx, notice.Receiver) {
		delivery = v1.Delivery_DELIVERY_FOLLOW_UP
	}
	unlock := s.lock(notice.Receiver)
	if running, _ := s.App.AgentRuntimeStatus(ctx, resolve(notice.Receiver)); !running.Online {
		delivery = v1.Delivery_DELIVERY_UNSPECIFIED
	}
	sent, err := s.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{ItemId: notice.Receiver, Text: text, Delivery: delivery, ClientMessageId: noticePrefix + notice.EventID, StartMode: v1.AgentMode_AGENT_MODE_HEADLESS}))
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
			for _, notice := range held {
				if seen[notice.Receiver] {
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
