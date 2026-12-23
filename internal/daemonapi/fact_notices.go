package daemonapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// Fact notices tell an item's agent what someone else did for it: ran a
// command from its reply, merged its request, granted it access. They are
// written by wi, not in the name of whoever acted, so the agent reads them as
// facts rather than as its user's instructions. They go only to a running
// agent, except a request_changes verdict may start its author. They wait
// while it is busy, joined with facts of the same kind that arrive meanwhile.
const (
	noticeRan     = "ran"
	noticeMerged  = "merged"
	noticeGranted = "granted"
	noticeVerdict = "verdict"
)

func factNotice(kind string) bool {
	return kind == noticeRan || kind == noticeMerged || kind == noticeGranted || kind == noticeVerdict
}

// noticeOutputTail bounds the output a Run notice quotes.
const (
	noticeOutputLines = 20
	noticeOutputBytes = 1500
)

// noticeFact tells receiverID's running agent text, after this request,
// about what origin's actor did. Nothing is said about an item's own actions.
func (s *Server) noticeFact(origin model.Origin, receiverID, kind, text string) {
	if receiverID == "" || origin.Actor == model.ItemPrincipal(receiverID) || !s.startCallback() {
		return
	}
	person := ""
	if model.PrincipalItem(origin.Actor) == "" {
		person = origin.Actor
	}
	noticeCtx := model.WithOrigin(s.ctx, origin)
	go func() {
		defer s.callbacks.Done()
		s.deliverFact(noticeCtx, heldNotice{Receiver: receiverID, Sender: receiverID, Kind: kind, EventID: kind + "-" + id(), Turns: 1, Text: text, For: person, HeldAt: time.Now().UTC()})
	}()
}

func (s *Server) deliverFact(ctx context.Context, notice heldNotice) {
	if receiver, err := s.canonical(ctx, notice.Receiver, 0); err != nil || receiver.Manifest.State == model.StateClosed {
		return
	}
	running, _ := s.App.AgentRuntimeStatus(ctx, resolve(notice.Receiver))
	if !running.Online && !notice.Start {
		return
	}
	if running.Online && s.App.AgentBusy(ctx, notice.Receiver) {
		s.holdFact(notice)
		s.recheckHeld(ctx, notice.Receiver)
		return
	}
	if err := s.sendNotice(ctx, notice); err != nil {
		// Held, not lost, as for a busy agent.
		fmt.Fprintf(os.Stderr, "wi: %s notice to %s: %v; held\n", notice.Kind, notice.Receiver, err)
		s.holdFact(notice)
		s.retryHeldSoon(notice.Receiver, 0)
	}
}

// holdFact keeps a fact for a busy agent, after those of its kind already
// held.
func (s *Server) holdFact(notice heldNotice) {
	s.notices.mu.Lock()
	defer s.notices.mu.Unlock()
	database := s.Core.Database()
	var held heldNotice
	if found, err := database.ReadProjection(heldNoticesProjection, notice.key(), &held); err == nil && found && held.Text != "" {
		notice.Text = held.Text + "\n\n" + strings.Replace(notice.Text, "wi notice: ", "", 1)
		notice.Start = notice.Start || held.Start
	}
	value, err := json.Marshal(notice)
	if err != nil {
		return
	}
	_ = database.UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: notice.key(), Value: value}})
}

// someone names who acted, as receiverID's agent knows them.
func (s *Server) someone(ctx context.Context, receiverID, principal string) string {
	if itemID := model.PrincipalItem(principal); itemID != "" {
		if item, err := s.canonical(ctx, itemID, 0); err == nil {
			return fmt.Sprintf("item %q (%s)", item.Manifest.Title, itemID)
		}
		return "item " + itemID
	}
	if principal != "" && s.ownsItem(ctx, principal, receiverID) {
		return "Your user"
	}
	if principal == "" {
		return "Someone"
	}
	return principal
}

// ranText is a Run's notice: what ran, as whom, and how it ended.
func ranText(who, ranAs, command, ending, output string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "wi notice: %s ran a command from your reply in your checkout, as %s. %s\n\n```bash\n%s\n```\n", who, ranAs, ending, strings.TrimRight(command, "\n"))
	if tail := outputTail20(output); tail != "" {
		fmt.Fprintf(&b, "\nLast output:\n\n```\n%s\n```\n", tail)
	}
	return b.String()
}

// outputTail20 is the end of a command's output, as a notice quotes it.
func outputTail20(output string) string {
	output = strings.TrimRight(output, "\n")
	lines := strings.Split(output, "\n")
	if len(lines) > noticeOutputLines {
		lines = lines[len(lines)-noticeOutputLines:]
	}
	tail := strings.Join(lines, "\n")
	if len(tail) > noticeOutputBytes {
		cut := len(tail) - noticeOutputBytes
		for cut < len(tail) && !utf8RuneStart(tail[cut]) {
			cut++
		}
		tail = "…" + tail[cut:]
	}
	return strings.ReplaceAll(tail, "```", "'''")
}

// targetText names an access target for an agent.
func (s *Server) targetText(ctx context.Context, target model.AccessTarget) string {
	switch target.Kind {
	case model.AccessTargetItem:
		if item, err := s.canonical(ctx, target.ID, 0); err == nil {
			return fmt.Sprintf("item %q (%s)", item.Manifest.Title, target.ID)
		}
		return "item " + target.ID
	case model.AccessTargetBranch:
		return fmt.Sprintf("branch %s of repository %s", target.ID, target.RepositoryID)
	case model.AccessTargetEveryItem:
		if target.RepositoryID != "" {
			return "every item in repository " + target.RepositoryID
		}
		return "every item"
	}
	return fmt.Sprintf("%s %s", target.Kind, target.ID)
}

// noticeMerged tells an item's agent that someone merged its work.
func (s *Server) noticeMerged(merger model.Origin, itemID, revision, branch, commit string) {
	short := commit
	if len(short) > 12 {
		short = short[:12]
	}
	who := s.someone(s.ctx, itemID, merger.Actor)
	s.noticeFact(merger, itemID, noticeMerged, fmt.Sprintf("wi notice: %s merged your work, revision %s, into %s as %s. A merge request you had for it is done.", who, revision, branch, short))
}
