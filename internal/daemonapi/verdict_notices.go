package daemonapi

import (
	"context"
	"fmt"
	"time"

	reviewcore "github.com/regb/workitem/internal/app/core/review"
	"github.com/regb/workitem/internal/model"
)

// noticeVerdict reports a newly recorded verdict, never an idempotent retry.
// Like other facts it is wi's notice, not the reviewer's instructions. Only
// request_changes to the author may start a stopped agent; owners must be running.
func (s *Server) noticeReviewVerdict(ctx context.Context, itemID, revision, kind, summary string) {
	if !reviewcore.ValidVerdict(kind) {
		return
	}
	item, err := s.canonical(ctx, itemID, 0)
	if err != nil {
		return
	}
	origin := model.ActingOrigin(ctx)
	for _, receiverID := range []string{itemID, model.PrincipalItem(item.Manifest.Owner)} {
		if receiverID == "" || origin.Actor == model.ItemPrincipal(receiverID) {
			continue
		}
		who := s.someone(ctx, receiverID, origin.Actor)
		text := fmt.Sprintf("wi notice: %s recorded %s on item %q (%s), revision %s.", who, kind, item.Manifest.Title, itemID, revision)
		if summary != "" {
			text += "\n\nReview summary:\n" + summary
		}
		if kind == "request_changes" {
			text += fmt.Sprintf("\n\nAddress the review threads with `wi review threads --item %s --unresolved --json` and `wi review diff %s --item %s --patch`. Reply with `wi review reply`, then request the merge again with `wi merge --item %s --request`. Addressed evidence does not resolve reviewer concerns.", itemID, revision, itemID, itemID)
		}
		notice := heldNotice{Receiver: receiverID, Sender: receiverID, Kind: noticeVerdict, EventID: "verdict-" + id(), Turns: 1, Text: text, HeldAt: time.Now().UTC(), Start: receiverID == itemID && kind == "request_changes"}
		if model.PrincipalItem(origin.Actor) == "" {
			notice.For = origin.Actor
		}
		if !s.startCallback() {
			continue
		}
		go func() {
			defer s.callbacks.Done()
			s.deliverFact(model.WithOrigin(s.ctx, origin), notice)
		}()
	}
}
