package daemonapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// refreshMergeRequestConflicts is also called after daemon-owned branch moves,
// so their resulting conflict notices need not wait for the observation sweep.
func (s *Server) refreshMergeRequestConflicts(ctx context.Context, repositoryID, branch string) {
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
		text := fmt.Sprintf("wi notice: merge request %s into %s conflicts with its target. Rebase onto %s, resolve the conflicts in your checkout, and request a merge again.\nConflicting files: %s\nTarget commits since the revision base:\n%s", conflict.RevisionID, conflict.TargetBranch, conflict.TargetBranch, strings.Join(conflict.Files, ", "), strings.Join(conflict.Commits, "\n"))
		notice := heldNotice{Receiver: m.ID, Sender: m.ID, Kind: "merge_conflict", RequestID: conflict.RequestID, EventID: "merge-conflict-" + id(), Text: text, HeldAt: time.Now().UTC()}
		value, err := json.Marshal(notice)
		if err != nil {
			continue
		}
		if err := s.Core.Database().UpdateProjections([]coordinator.ProjectionUpdate{{Projection: heldNoticesProjection, Key: notice.key(), Value: value}}); err != nil {
			continue
		}
		s.deliverHeld(ctx, m.ID)
	}
}

// Git can move refs outside the public API on host placements. Recheck pending
// requests as well as after API moves, including after a daemon restart.
func (s *Server) mergeRequestConflictLoop() {
	defer s.callbacks.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
			s.refreshMergeRequestConflicts(ctx, "", "")
			cancel()
		}
	}
}
