package app

import (
	"context"
	"errors"

	reviewcore "github.com/regb/workitem/internal/app/core/review"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
)

type CheckpointOptions struct {
	ResolveOptions
	CaptureID, ClaimID, Trigger string
	ClaimGeneration             uint64
}

// CheckpointResult is what a capture recorded. Reused: a retry of the same
// capture, answered from its record. Unchanged: the checkout repeated
// Revision's content, so no revision was added. Head is the HEAD the capture
// saw, which an unchanged revision may predate.
type CheckpointResult struct {
	State     reviewcore.State
	Revision  reviewcore.Revision
	Reused    bool
	Unchanged bool
	Head      string
}

func (a *App) CaptureCheckpoint(ctx context.Context, opts CheckpointOptions) (CheckpointResult, error) {
	if !validReviewOperation(opts.CaptureID) {
		return CheckpointResult{}, errors.New("capture identity required")
	}
	m, err := a.ResolveItem(ctx, opts.ResolveOptions)
	if err != nil {
		return CheckpointResult{}, err
	}
	digest := reviewDigest(struct {
		ID, Claim, Trigger string
		Generation         uint64
	}{opts.CaptureID, opts.ClaimID, opts.Trigger, opts.ClaimGeneration})
	existing := func(state reviewcore.State) (CheckpointResult, bool, error) {
		if old, ok := state.Operations[opts.CaptureID]; ok {
			if old.Digest != digest {
				return CheckpointResult{}, true, errors.New("capture identity reused with different input")
			}
			r, err := state.Find(old.Revision)
			return CheckpointResult{State: state, Revision: r, Reused: true, Head: r.Head}, true, err
		}
		return CheckpointResult{}, false, nil
	}
	state, err := a.ReviewRecords.LoadReview(ctx, m.ID)
	if err != nil {
		return CheckpointResult{}, err
	}
	if out, found, err := existing(state); found {
		return out, err
	}
	releaseCapture, err := a.lockReviewCapture(ctx, m.ID)
	if err != nil {
		return CheckpointResult{}, err
	}
	defer releaseCapture()
	state, err = a.ReviewRecords.LoadReview(ctx, m.ID)
	if err != nil {
		return CheckpointResult{}, err
	}
	if out, found, err := existing(state); found {
		return out, err
	}
	previousHead := ""
	if n := len(state.Revisions); n > 0 {
		previousHead = state.Revisions[n-1].Head
	}
	trigger := opts.Trigger
	if trigger == "" {
		trigger = "manual"
	}
	snapshot, err := a.reviewSnapshot(ctx, m, opts.CaptureID, trigger, opts.ClaimID, opts.ClaimGeneration)
	if err != nil {
		return CheckpointResult{}, err
	}
	rebased := a.rebasedRevision(ctx, m, state, snapshot)
	// Git work never holds the item operation lock: sends and controls remain
	// independent. Recheck ownership and allocate the revision under that lock.
	m, guard, err := a.lockItemOperation(ctx, opts.ResolveOptions)
	if err != nil {
		return CheckpointResult{}, err
	}
	if workspacecore.IsClone(m) {
		// A clone's capture is an export. After the locks are released, as a
		// tracked task the daemon waits for at shutdown: an export that moved
		// the branch refreshes the slots that see it; one refused by the
		// fence tells the agent to rebase.
		manifest, head := m, snapshot.Head
		defer a.inBackground(ctx, cloneRefreshTimeout, func(ctx context.Context) {
			a.afterCloneExport(ctx, manifest, previousHead, head)
		})
	}
	defer guard.Release()
	state, err = a.ReviewRecords.LoadReview(ctx, m.ID)
	if err != nil {
		return CheckpointResult{}, err
	}
	if out, found, err := existing(state); found {
		return out, err
	}
	if !reviewClaimMatches(m, opts.ClaimID, opts.ClaimGeneration) {
		return CheckpointResult{}, ErrReviewChanged
	}
	// The checkout as it was: one revision per content, so a turn that
	// changed nothing adds none, and a request or merge right after a review
	// lands on the reviewed revision.
	if same, ok := state.Unchanged(snapshot); ok {
		a.discardSnapshot(ctx, m, snapshot)
		// An automatic capture leaves no record; one asked for keeps its
		// identity, so that a retry answers the same.
		if trigger != "settled" {
			state.RememberOperation(opts.CaptureID, reviewcore.Receipt{Kind: "capture", Revision: same.ID, Digest: digest})
			if err := a.ReviewRecords.StoreReview(ctx, state, state.Version, opts.CaptureID, "revision_unchanged", map[string]string{"revision_id": same.ID}); err != nil {
				return CheckpointResult{}, err
			}
			state.Version++
		}
		return CheckpointResult{State: state, Revision: same, Unchanged: true, Head: snapshot.Head}, nil
	}
	r, carried := addRevisionCarrying(&state, snapshot, rebased)
	state.RememberOperation(opts.CaptureID, reviewcore.Receipt{Kind: "capture", Revision: r.ID, Digest: digest})
	if err := a.ReviewRecords.StoreReview(ctx, state, state.Version, opts.CaptureID, "revision_created", map[string]string{"revision_id": r.ID, "verdicts_carried_from": carried}); err != nil {
		return CheckpointResult{}, err
	}
	state.Version++
	return CheckpointResult{State: state, Revision: r, Head: r.Head}, nil
}

// rebasedRevision is the latest revision when snapshot holds its change
// rebased onto a newer base, so that its verdicts carry over; "" otherwise.
// The Git check runs before the item lock, as all capture Git work does; the
// capture lock keeps the latest revision from changing meanwhile.
func (a *App) rebasedRevision(ctx context.Context, m model.Manifest, state reviewcore.State, snapshot reviewcore.Revision) string {
	last, ok := state.RebaseCandidate(snapshot)
	if !ok {
		return ""
	}
	trivial, err := gitpkg.New("git").TrivialRebase(ctx, m.Repository.OperationalRoot(), last.Base, last.Commit, snapshot.Base, snapshot.Tree)
	if err != nil || !trivial {
		return ""
	}
	return last.ID
}

// addRevisionCarrying records snapshot as a new revision, and carries the
// verdicts of rebased onto it while rebased is still the latest revision.
// It returns the revision and the one verdicts were carried from, if any.
func addRevisionCarrying(state *reviewcore.State, snapshot reviewcore.Revision, rebased string) (reviewcore.Revision, string) {
	latest := ""
	if n := len(state.Revisions); n > 0 {
		latest = state.Revisions[n-1].ID
	}
	r := state.AddRevision(snapshot)
	if rebased != "" && rebased == latest && state.CarryVerdicts(rebased, r.ID) > 0 {
		return r, rebased
	}
	return r, ""
}

// discardSnapshot removes the ref of a snapshot that repeated a revision. It
// is best effort: a ref left behind is unreferenced and holds nothing new.
func (a *App) discardSnapshot(ctx context.Context, m model.Manifest, snapshot reviewcore.Revision) {
	_ = gitpkg.New("git").DiscardReviewSnapshot(ctx, m.Repository.OperationalRoot(), snapshot.Ref, snapshot.Commit)
}
func reviewClaimMatches(m model.Manifest, id string, generation uint64) bool {
	return m.State == model.StateActive && m.Checkout.Claim != nil && m.Checkout.Claim.ID == id && m.Checkout.Claim.Generation == generation
}
