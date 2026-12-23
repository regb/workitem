package daemonapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// refreshMergeRequestConflicts checks requests after daemon-owned branch moves.
func (s *Server) refreshMergeRequestConflicts(ctx context.Context, repositoryID, branch string) {
	// Clone slots that see the moved branch get its new head first.
	s.App.RefreshCloneUpstreams(ctx, repositoryID, branch)
	items, _ := s.App.Store.ListManifests()
	for _, m := range items {
		if m.State == model.StateClosed || repositoryID != "" && m.Repository.ID != repositoryID {
			continue
		}
		state, err := s.App.ReviewRecordsFor(ctx, resolve(m.ID))
		if err != nil {
			continue
		}
		request := state.OutstandingRequest()
		if request == nil || branch != "" && request.Target.Branch != branch {
			continue
		}
		conflict, err := s.App.RefreshMergeRequestConflict(ctx, resolve(m.ID))
		if err != nil || conflict == nil {
			continue
		}
		rebaseOnto := conflict.TargetBranch
		if workspacecore.IsClone(m) {
			// The slot sees the target as origin/upstream, refreshed now.
			_ = s.App.RefreshCloneSlot(ctx, m.ID)
			rebaseOnto = "origin/upstream"
		}
		text := fmt.Sprintf("wi notice: merge request %s into %s conflicts with its target. Rebase onto %s, resolve the conflicts in your checkout, and request a merge again.\nConflicting files: %s\nTarget commits since the revision base:\n%s", conflict.RevisionID, conflict.TargetBranch, rebaseOnto, strings.Join(conflict.Files, ", "), strings.Join(conflict.Commits, "\n"))
		s.holdTextNotice(ctx, heldNotice{Receiver: m.ID, Sender: m.ID, Kind: "merge_conflict", RequestID: conflict.RequestID, EventID: "merge-conflict-" + id(), Text: text, HeldAt: time.Now().UTC()})
	}
}

// holdTextNotice holds a notice written now and delivers what can be.
func (s *Server) holdTextNotice(ctx context.Context, notice heldNotice) {
	if s.keepTextNotice(notice) {
		s.deliverHeld(ctx, notice.Receiver)
	}
}

func (s *Server) keepTextNotice(notice heldNotice) bool {
	value, err := json.Marshal(notice)
	if err != nil {
		return false
	}
	return s.Core.Database().UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: notice.key(), Value: value}}) == nil
}

// slotNotice tells an item's agent about its clone slot. The operation that
// found out may hold the item's lock, which delivery takes: it comes after.
func (s *Server) slotNotice(_ context.Context, item, kind, text string) {
	if !s.keepTextNotice(heldNotice{Receiver: item, Sender: item, Kind: kind, EventID: kind + "-" + id(), Text: text, HeldAt: time.Now().UTC()}) {
		return
	}
	s.callbackMu.Lock()
	defer s.callbackMu.Unlock()
	if s.callbacksClosed {
		return
	}
	s.callbacks.Add(1)
	go func() {
		defer s.callbacks.Done()
		// An agent being started is running once the lock is free.
		s.lock(item)()
		ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
		defer cancel()
		s.deliverHeld(ctx, item)
	}()
}
