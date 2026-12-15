package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/lock"

	reviewcore "github.com/regb/workitem/internal/app/core/review"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"

	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
)

type mergeGit interface {
	DefaultBranch(context.Context, string) (string, error)
	ResolveBranchSHA(context.Context, string, string) (string, error)
	RevParse(context.Context, string, string) (string, error)
	StoreMerge(context.Context, string, string, string, string, string, bool, string) (gitpkg.StoreMergeResult, error)
	PublishMergeRefs(context.Context, string, string, string, string, string, string) error
	ReviewPatchEqual(context.Context, string, string, string, string, string) (bool, error)
	ReviewTree(context.Context, string, string) (string, error)
	IsAncestor(context.Context, string, string, string) (bool, error)
	UpdateRef(context.Context, string, string, string, string, string) error
	TargetWorktreeForBranch(context.Context, string, string) (*gitpkg.WorktreeInfo, error)
	DiffNameOnly(context.Context, string, string, string) ([]string, error)
}

type MergeOptions struct {
	Selector       string
	Target         string
	CWD            string
	Env            map[string]string
	Local          bool
	Rebase         bool
	Message        string
	RevisionID     string
	Actor          string
	RequireRequest bool
	Requirements   []reviewcore.Requirement
	// ResolveRequirements refreshes reviewer eligibility under the operation
	// lock, overriding Requirements when set.
	ResolveRequirements func(context.Context) ([]reviewcore.Requirement, error)
	// ByOwnAgent means the item's running agent asked, from inside its
	// turn, which waits on the merge: that turn does not hold it back.
	ByOwnAgent bool
}

// MergeApprovalError means the captured revision does not meet the merge's
// approval requirements. No source or target refs were changed.
type MergeApprovalError struct {
	RevisionID string
	Unmet      []string
}

func (e *MergeApprovalError) Error() string {
	return fmt.Sprintf("revision %s is not approved for merging: it lacks %s; nothing was merged", e.RevisionID, strings.Join(e.Unmet, ", "))
}

type MergeResult struct {
	NotWhatWasReviewed bool   `json:"not_what_was_reviewed"`
	RevisionID         string `json:"revision_id,omitempty"`
	Commit             string `json:"commit,omitempty"`
	Tree               string `json:"tree,omitempty"`
	SourceCommitted    bool   `json:"source_committed"`
	SourceAdvanced     bool   `json:"source_advanced"`
	Recorded           bool   `json:"recorded"`

	UpstreamSync            *coordinator.RepositorySyncResult `json:"upstream_sync,omitempty"`
	WorkItemID              string                            `json:"work_item_id"`
	SourceBranch            string                            `json:"source_branch"`
	SourcePath              string                            `json:"source_path"`
	SourceOldSHA            string                            `json:"source_old_sha"`
	SourceNewSHA            string                            `json:"source_new_sha,omitempty"`
	TargetBranch            string                            `json:"target_branch"`
	TargetOldSHA            string                            `json:"target_old_sha"`
	TargetWorktreePath      string                            `json:"target_worktree_path,omitempty"`
	TargetManagedWorkItemID string                            `json:"target_managed_work_item_id,omitempty"`
	Rebased                 bool                              `json:"rebased"`
	TargetAdvanced          bool                              `json:"target_advanced"`
	TargetSynced            bool                              `json:"target_synced"`
	Warnings                []string                          `json:"warnings"`
}

func (a *App) MergeWorkItem(ctx context.Context, opts MergeOptions) (result MergeResult, resultErr error) {
	if opts.Rebase && opts.Message != "" {
		return MergeResult{}, fmt.Errorf("--message is only used by squash merge")
	}
	if strings.TrimSpace(opts.Target) == "" {
		m, err := a.ResolveItem(ctx, ResolveOptions{Selector: opts.Selector, CWD: opts.CWD, Env: opts.Env})
		if err != nil {
			return MergeResult{}, err
		}
		if m.Repository.ID == "" {
			return MergeResult{}, fmt.Errorf("merge requires an item in a registered repository")
		}
		target, err := a.ResolveMergeTarget(ctx, m, "")
		if err != nil {
			return MergeResult{}, err
		}
		opts.Target = target.Branch
	}
	// The merge's commit is the merger's: without a Git identity it would
	// fail only after the merge input was captured.
	if m, err := a.ResolveItem(ctx, ResolveOptions{Selector: opts.Selector, CWD: opts.CWD, Env: opts.Env}); err == nil && m.Repository.ID != "" {
		if err := a.storeGit().CommitIdentity(ctx, m.Repository.OperationalRoot()); err != nil {
			return MergeResult{}, err
		}
	}
	// A clone slot sees its upstream as it was when last refreshed: refresh
	// it before the merge is attempted, so a refusal names current commits.
	if err := a.refreshCloneBeforeMerge(ctx, ResolveOptions{Selector: opts.Selector, CWD: opts.CWD, Env: opts.Env}); err != nil {
		return MergeResult{}, err
	}
	input, err := a.captureMergeInput(ctx, opts)
	if err != nil {
		return MergeResult{}, err
	}
	m, operation, err := a.lockItemOperation(ctx, ResolveOptions{Selector: opts.Selector, CWD: opts.CWD, Env: opts.Env})
	if err != nil {
		return MergeResult{}, err
	}
	defer operation.Release()
	if err := a.ensureMergeIdle(ctx, m.ID, opts.ByOwnAgent); err != nil {
		return MergeResult{WorkItemID: m.ID, RevisionID: input.ID}, err
	}
	res := MergeResult{WorkItemID: m.ID, SourceBranch: expectedCheckoutBranch(m), Warnings: []string{}, RevisionID: input.ID}
	if m.State != model.StateActive {
		return res, fmt.Errorf("work item %s is %s; merge requires an active item", m.ID, m.State)
	}
	if !m.Checkout.Present() || m.Checkout.Claim == nil {
		return res, fmt.Errorf("work item %s has no checkout; start it before merging", m.ID)
	}
	if !reviewClaimMatches(m, input.ClaimID, input.ClaimGeneration) {
		return res, ErrReviewChanged
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return res, err
	}
	// The checkout where the merge's Git checks run, as the slot sees it.
	res.SourcePath = slot.Path()
	if input.Head == "" {
		return res, fmt.Errorf("merge input snapshot required")
	}
	mg, ok := a.Git.(mergeGit)
	if !ok {
		return res, fmt.Errorf("configured Git adapter does not support merge operations")
	}
	if err := workspacecore.GitOperations(slot).EnsureNoOperationInProgress(ctx, "merge"); err != nil {
		return res, err
	}
	branch, err := workspacecore.GitOperations(slot).CurrentBranch(ctx)
	if err != nil {
		return res, fmt.Errorf("inspect source branch: %w", err)
	}
	if branch == "" {
		return res, fmt.Errorf("source checkout is detached; expected branch %s", res.SourceBranch)
	}
	if branch != res.SourceBranch {
		return res, fmt.Errorf("checkout branch mismatch at %s: expected %s, found %s; repair the worktree before continuing", res.SourcePath, res.SourceBranch, branch)
	}
	if err := workspacecore.GitOperations(slot).EnsureNoUnmerged(ctx); err != nil {
		return res, err
	}
	repoRoot := m.Repository.OperationalRoot()
	target := strings.TrimSpace(opts.Target)
	if target == res.SourceBranch {
		return res, fmt.Errorf("target branch %s is the source branch", target)
	}
	res.TargetBranch = target
	if m.Repository.ID != "" {
		var source coordinator.RepositorySourceResult
		client := a.coordinatorClient()
		if a.DaemonSocketPath != "" {
			err = client.Call(ctx, coordinator.MethodRepositorySource, coordinator.RepositorySourceRequest{Selector: m.Repository.ID, MetadataOnly: true, ObserveUpstream: true}, &source)
			if err != nil {
				return res, err
			}
			if !opts.Local && source.Repository.UpstreamSource != "git" {
				return res, fmt.Errorf("daemon does not support Git-owned tracking; restart it before merging")
			}
			if source.PendingSync {
				return res, fmt.Errorf("finish or abort pending repository reconciliation before merging")
			}
			if source.Repository.UpstreamError != "" && target == source.Repository.IntegrationBranch && !opts.Local {
				return res, fmt.Errorf("inspect Git upstream: %s", source.Repository.UpstreamError)
			}
			if source.Repository.Upstream != nil && target == source.Repository.IntegrationBranch && !opts.Local {
				synced, syncErr := client.SyncRepository(ctx, coordinator.RepositorySyncRequest{Selector: m.Repository.ID})
				if syncErr != nil {
					return res, fmt.Errorf("synchronize integration base before merge: %w", syncErr)
				}
				res.UpstreamSync = &synced
			}
		}
		guard, lockErr := lock.Acquire(ctx, gitpkg.IntegrationLockPath(repoRoot))
		if lockErr != nil {
			return res, lockErr
		}
		defer guard.Release()
		if a.DaemonSocketPath != "" {
			var current coordinator.RepositorySourceResult
			err = client.Call(ctx, coordinator.MethodRepositorySource, coordinator.RepositorySourceRequest{Selector: m.Repository.ID, MetadataOnly: true, ObserveUpstream: true}, &current)
			if err != nil {
				return res, err
			}
			if !opts.Local && current.Repository.UpstreamError != "" {
				return res, fmt.Errorf("Git upstream became invalid during integration preflight: %s", current.Repository.UpstreamError)
			}
			if current.PendingSync || !reflect.DeepEqual(current.Repository.Upstream, source.Repository.Upstream) {
				return res, fmt.Errorf("repository synchronization policy changed; retry merge")
			}
			if res.UpstreamSync != nil {
				sha, err := mg.ResolveBranchSHA(ctx, repoRoot, target)
				if err != nil {
					return res, err
				}
				if sha != res.UpstreamSync.LocalSHA {
					return res, fmt.Errorf("integration branch moved after upstream synchronization; retry merge")
				}
			}
		}
		if err := workspacecore.GitOperations(slot).EnsureNoOperationInProgress(ctx, "merge"); err != nil {
			return res, err
		}
		if branch, err := workspacecore.GitOperations(slot).CurrentBranch(ctx); err != nil {
			return res, err
		} else if branch != res.SourceBranch {
			return res, fmt.Errorf("source branch changed during integration preflight; expected %s, found %s", res.SourceBranch, branch)
		}
		if err := workspacecore.GitOperations(slot).EnsureNoUnmerged(ctx); err != nil {
			return res, err
		}
	}
	res.SourceOldSHA, err = workspacecore.GitOperations(slot).Head(ctx)
	if err != nil {
		return res, fmt.Errorf("resolve source HEAD: %w", err)
	}
	targetWorktree, err := mg.TargetWorktreeForBranch(ctx, repoRoot, target)
	if err != nil {
		return res, fmt.Errorf("inspect target worktree: %w", err)
	}
	var targetSlot workspacecore.Slot
	targetClone := false
	if targetWorktree == nil {
		// A target checked out in another item's clone slot has no worktree
		// of the store. Its slot is exported first, so the store's branch is
		// the target's real head; its uncommitted work stays in the slot.
		cloneTarget, found, err := a.cloneItemForBranch(m.Repository.ID, target, m.ID)
		if err != nil {
			return res, err
		}
		if found {
			targetOperation, err := lock.TryAcquire(a.Store.LockPath(cloneTarget.ID) + ".operation")
			if err != nil {
				return res, fmt.Errorf("target item is busy; retry merge: %w", err)
			}
			defer targetOperation.Release()
			lockedTarget, err := a.ResolveItem(ctx, ResolveOptions{Selector: cloneTarget.ID})
			if err != nil {
				return res, err
			}
			if !reviewClaimMatches(lockedTarget, cloneTarget.Checkout.Claim.ID, cloneTarget.Checkout.Claim.Generation) || !workspacecore.IsClone(lockedTarget) {
				return res, fmt.Errorf("target workspace claim changed; retry merge")
			}
			targetSlot, err = a.workspaceSlots().Slot(ctx, lockedTarget)
			if err != nil {
				return res, err
			}
			if err := targetSlot.Ensure(ctx); err != nil {
				return res, fmt.Errorf("target branch %s is in an unavailable slot: %w", target, err)
			}
			exported, err := targetSlot.Export(ctx)
			if err != nil {
				return res, fmt.Errorf("export target slot: %w", err)
			}
			if exported.Behind {
				return res, fmt.Errorf("target item %s is behind its branch; its agent must rebase onto origin/self before anything merges into it; target unchanged", cloneTarget.ID)
			}
			targetClone = true
			res.TargetManagedWorkItemID = cloneTarget.ID
		}
	}
	res.TargetOldSHA, err = mg.ResolveBranchSHA(ctx, repoRoot, target)
	if err != nil {
		return res, fmt.Errorf("target must be an existing local branch %q: %w", target, err)
	}
	if targetWorktree != nil {
		if target == m.Repository.IntegrationBranch {
			return res, fmt.Errorf("integration branch %s is checked out at %s; release that checkout before merging", target, targetWorktree.Path)
		}
		if !model.IsManagedSlotPath(a.Store.WorktreesDir(), m.Repository.ID, targetWorktree.Path) {
			return res, fmt.Errorf("target branch %s is checked out in external worktree %s; wi will not modify an unmanaged checkout; choose an unchecked-out target or manage that worktree with Git", target, targetWorktree.Path)
		}
		res.TargetWorktreePath = targetWorktree.Path
		targetItem, err := a.Store.FindByWorktree(targetWorktree.Path)
		if err != nil {
			return res, fmt.Errorf("target branch %s has no managed item at worktree %s: %w", target, targetWorktree.Path, err)
		}
		if targetItem.Checkout.Claim == nil {
			return res, fmt.Errorf("target item has no workspace claim; retry merge")
		}
		// Do not wait while holding the source and repository locks: a merge
		// in the opposite direction may already hold the target item lock.
		targetOperation, err := lock.TryAcquire(a.Store.LockPath(targetItem.ID) + ".operation")
		if err != nil {
			return res, fmt.Errorf("target item is busy; retry merge: %w", err)
		}
		defer targetOperation.Release()
		lockedTarget, err := a.ResolveItem(ctx, ResolveOptions{Selector: targetItem.ID})
		if err != nil {
			return res, err
		}
		if !reviewClaimMatches(lockedTarget, targetItem.Checkout.Claim.ID, targetItem.Checkout.Claim.Generation) {
			return res, fmt.Errorf("target workspace claim changed; retry merge")
		}
		if lockedTarget.Repository.ID != m.Repository.ID {
			return res, fmt.Errorf("target item belongs to another repository")
		}
		targetSlot, err = a.workspaceSlots().Slot(ctx, lockedTarget)
		if err != nil {
			return res, err
		}
		if err := targetSlot.Ensure(ctx); err != nil {
			return res, fmt.Errorf("target branch %s is registered at unavailable worktree %s; repair it: %w", target, targetWorktree.Path, err)
		}
		if _, err := targetSlot.Export(ctx); err != nil {
			return res, err
		}
		if branch, err := workspacecore.GitOperations(targetSlot).CurrentBranch(ctx); err != nil || branch != target {
			return res, fmt.Errorf("target checkout branch changed; retry merge")
		}
		if err := workspacecore.GitOperations(targetSlot).EnsureNoOperationInProgress(ctx, "update target checkout"); err != nil {
			return res, err
		}
		res.TargetManagedWorkItemID = targetItem.ID
	}

	if res.SourceOldSHA != input.CapturedHead {
		return res, fmt.Errorf("source HEAD changed after merge-input capture; target unchanged")
	}
	state, err := a.ReviewRecords.LoadReview(ctx, m.ID)
	if err != nil {
		return res, err
	}
	// Verdict mutations take this same operation lock, held through ref
	// publication and merge recording. No verdict can land after this check
	// but before the target publishes.
	requirements := opts.Requirements
	if opts.ResolveRequirements != nil {
		requirements, err = opts.ResolveRequirements(ctx)
		if err != nil {
			return res, err
		}
	}
	if len(requirements) > 0 {
		if unmet := state.Unmet(input.ID, requirements); len(unmet) > 0 {
			return res, &MergeApprovalError{RevisionID: input.ID, Unmet: unmet}
		}
	}
	if opts.RequireRequest {
		request := state.OutstandingRequest()
		if request == nil || request.Revision != input.ID || strings.TrimPrefix(request.Target.Branch, "refs/heads/") != target {
			return res, fmt.Errorf("matching outstanding merge request required; target unchanged")
		}
	}
	unresolved := 0
	for _, thread := range state.Threads {
		if thread.Status() != "resolved" && thread.Status() != "withdrawn" {
			unresolved++
		}
	}
	if unresolved > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%d unresolved review threads; merge is not blocked", unresolved))
	}
	if len(state.Drafts) > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%d unpublished review drafts", len(state.Drafts)))
	}
	message := opts.Message
	if strings.TrimSpace(message) == "" {
		message = m.Title
	}
	merged, err := mg.StoreMerge(ctx, repoRoot, input.Base, input.Commit, input.Head, res.TargetOldSHA, opts.Rebase, message)
	if err != nil {
		var conflict *gitpkg.MergeConflictError
		if errors.As(err, &conflict) && workspacecore.IsClone(m) {
			// The agent rebases in its slot: give it the target's commits.
			if _, importErr := slot.Import(ctx); importErr != nil {
				res.Warnings = append(res.Warnings, "refresh slot after conflict: "+importErr.Error())
			}
		}
		return res, err
	}
	final, tree := merged.Commit, merged.Tree
	equal, err := mg.ReviewPatchEqual(ctx, repoRoot, input.Base, input.Commit, res.TargetOldSHA, final)
	if err != nil {
		return res, err
	}
	res.NotWhatWasReviewed = !equal
	res.Rebased = res.TargetOldSHA != input.Base
	if res.NotWhatWasReviewed {
		res.Warnings = append(res.Warnings, "merged patch is not what was reviewed")
	}
	if head, err := workspacecore.GitOperations(slot).Head(ctx); err != nil || head != res.SourceOldSHA {
		return res, fmt.Errorf("source branch or HEAD changed during trial merge; target unchanged")
	}
	ignored, err := workspacecore.GitOperations(slot).IgnoredPaths(ctx)
	if err != nil {
		return res, err
	}
	incoming, err := mg.DiffNameOnly(ctx, repoRoot, res.SourceOldSHA, final)
	if err != nil {
		return res, err
	}
	if overlap := overlappingPaths(ignored, incoming); len(overlap) > 0 {
		return res, fmt.Errorf("source ignored files overlap integration: %s; target unchanged", strings.Join(overlap, ", "))
	}
	copies, _, err := a.attachedCopies(ctx, m)
	if err != nil {
		return res, err
	}
	attached := map[string]bool{}
	var attachedPaths []string
	for _, copy := range copies {
		attached[copy.File] = true
		attachedPaths = append(attachedPaths, copy.File)
	}
	if overlap := overlappingPaths(attachedPaths, incoming); len(overlap) > 0 {
		return res, fmt.Errorf("source attached files overlap integration: %s; target unchanged", strings.Join(overlap, ", "))
	}
	if len(input.Excluded) > 0 {
		dirty, err := workspacecore.GitOperations(slot).StatusPaths(ctx)
		if err != nil {
			return res, err
		}
		var excluded []string
		for _, e := range input.Excluded {
			if e.Reason == "item attachment" && attached[e.Path] {
				continue
			}
			excluded = append(excluded, e.Path)
		}
		if overlap := overlappingPaths(dirty, excluded); len(overlap) > 0 {
			return res, fmt.Errorf("checkout contains changes excluded from the reviewed snapshot: %s; target unchanged", strings.Join(overlap, ", "))
		}
	}
	changes, err := a.uncommittedChanges(ctx, m)
	if err != nil {
		return res, err
	}
	if len(changes.Files) > 0 {
		if _, err := workspacecore.GitOperations(slot).CommitAll(ctx, "wi: uncommitted changes at merge", attachedPaths...); err != nil {
			return res, fmt.Errorf("commit merge input: %w", err)
		}
		res.SourceCommitted = true
	}
	exported, err := slot.Export(ctx, attachedPaths...)
	if err != nil {
		return res, err
	}
	if exported.Behind {
		return res, fmt.Errorf("the item's branch has commits its slot lacks; rebase onto origin/self and request again; target unchanged")
	}
	// After an export, what reaches a ref is what the store received
	// (ExportResult.Head), never the slot's word: a clone's Git may say
	// anything. The slot's reports below only detect motion and refuse.
	source := exported.Head
	if !workspacecore.IsClone(m) {
		if source, err = workspacecore.GitOperations(slot).Head(ctx); err != nil {
			return res, err
		}
	}
	delta, err := mg.DiffNameOnly(ctx, repoRoot, input.Commit, source)
	if err != nil {
		return res, err
	}
	if len(delta) > 0 {
		return res, fmt.Errorf("checkout changed after merge-input capture at %s; work retained in source, target unchanged", delta[0])
	}
	if err := a.ensureMergeClean(ctx, m); err != nil {
		return res, err
	}
	res.Commit, res.Tree, res.SourceNewSHA = final, tree, final
	if res.TargetWorktreePath != "" {
		dirty, err := workspacecore.GitOperations(targetSlot).StatusPaths(ctx)
		if err != nil {
			return res, err
		}
		ignored, err := workspacecore.GitOperations(targetSlot).IgnoredPaths(ctx)
		if err != nil {
			return res, err
		}
		dirty = append(dirty, ignored...)
		incoming, err := mg.DiffNameOnly(ctx, repoRoot, res.TargetOldSHA, final)
		if err != nil {
			return res, err
		}
		if overlap := overlappingPaths(dirty, incoming); len(overlap) > 0 {
			return res, fmt.Errorf("target checkout has changes overlapping incoming update: %s; target unchanged", strings.Join(overlap, ", "))
		}
	}
	if err := a.ensureMergeClean(ctx, m); err != nil {
		return res, err
	}
	currentBranch, branchErr := workspacecore.GitOperations(slot).CurrentBranch(ctx)
	currentHead, headErr := workspacecore.GitOperations(slot).Head(ctx)
	if branchErr != nil || headErr != nil || currentBranch != res.SourceBranch || currentHead != source {
		return res, fmt.Errorf("source branch or HEAD changed before target publication")
	}
	if targetSlot != nil {
		if exported, err := targetSlot.Export(ctx); err != nil {
			return res, err
		} else if exported.Behind {
			return res, fmt.Errorf("target checkout fell behind its branch before publication")
		}
		branch, branchErr := workspacecore.GitOperations(targetSlot).CurrentBranch(ctx)
		head, headErr := workspacecore.GitOperations(targetSlot).Head(ctx)
		if branchErr != nil || headErr != nil || branch != target || head != res.TargetOldSHA {
			return res, fmt.Errorf("target checkout branch or HEAD changed before publication")
		}
		if err := workspacecore.GitOperations(targetSlot).EnsureNoOperationInProgress(ctx, "publish merge"); err != nil {
			return res, err
		}
	}
	if err := mg.PublishMergeRefs(ctx, repoRoot, "refs/heads/"+res.SourceBranch, source, "refs/heads/"+target, res.TargetOldSHA, final); err != nil {
		return res, fmt.Errorf("target changed during merge; source work retained, no target update: %w", err)
	}
	res.TargetAdvanced = final != res.TargetOldSHA
	res.SourceAdvanced = true
	// Retain successful target publication even if a later record/resource step
	// fails. There is no rollback or automatic replay after this point.
	durableCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	state, err = a.ReviewRecords.LoadReview(durableCtx, m.ID)
	if err != nil {
		return res, fmt.Errorf("target published at %s; load merge evidence: %w", final, err)
	}
	state.RecordMerge(reviewcore.Merge{Revision: input.ID, Actor: opts.Actor, NotWhatWasReviewed: res.NotWhatWasReviewed, Commit: final, Tree: tree, Target: "refs/heads/" + target, Before: res.TargetOldSHA, After: final, CreatedAt: a.now()})
	state.Base = final
	operationID, err := model.NewID()
	if err != nil {
		return res, err
	}
	if err := a.ReviewRecords.StoreReview(durableCtx, state, state.Version, operationID, "merged", map[string]string{"revision_id": input.ID, "commit": final, "target_before": res.TargetOldSHA, "target_after": final}); err != nil {
		return res, fmt.Errorf("target published at %s; recording merge failed: %w", final, err)
	}
	res.Recorded = true
	if workspacecore.IsClone(m) {
		// The store moved the item's branch; the slot has not seen it. The
		// import advances the slot's branch in place, or leaves it for its
		// agent to rebase onto origin/self.
		imported, err := slot.Import(durableCtx)
		if err != nil {
			return res, fmt.Errorf("target published at %s; source import failed: %w", final, err)
		}
		if imported.Behind {
			res.Warnings = append(res.Warnings, "the source slot moved during the merge and was left behind its branch; its agent must rebase onto origin/self")
		}
	} else {
		currentBranch, branchErr = workspacecore.GitOperations(slot).CurrentBranch(durableCtx)
		currentHead, headErr = workspacecore.GitOperations(slot).Head(durableCtx)
		if branchErr != nil || headErr != nil || currentBranch != res.SourceBranch || currentHead != final {
			return res, fmt.Errorf("target published at %s; source moved again, checkout synchronization skipped", final)
		}
		if err := workspacecore.GitOperations(slot).EnsureNoOperationInProgress(durableCtx, "synchronize merged source"); err != nil {
			return res, fmt.Errorf("target published at %s; source synchronization skipped: %w", final, err)
		}
		// Ref publication changed HEAD but not the source index. A two-tree update
		// refuses any concurrent edits that overlap the integration, preserving work.
		if err := workspacecore.GitOperations(slot).ReadTreeMergeUpdate(durableCtx, source, final); err != nil {
			return res, fmt.Errorf("target published at %s; source checkout synchronization failed, work preserved: %w", final, err)
		}
		if _, err := slot.Import(durableCtx); err != nil {
			return res, fmt.Errorf("target published at %s; source import failed: %w", final, err)
		}
	}
	if targetClone && res.TargetAdvanced {
		imported, err := targetSlot.Import(durableCtx)
		if err != nil {
			return res, fmt.Errorf("target published at %s; target import failed: %w", final, err)
		}
		res.TargetSynced = imported.Advanced
		if imported.Behind {
			res.Warnings = append(res.Warnings, "the target slot's changes overlap the merge or it moved; it is left behind its branch until its agent rebases onto origin/self")
		}
		data := map[string]any{"source_item_id": m.ID, "target_branch": target, "old_sha": res.TargetOldSHA, "new_sha": final, "slot_advanced": imported.Advanced}
		if err := a.Store.AppendEvent(durableCtx, res.TargetManagedWorkItemID, model.NewEvent(a.now(), "checkout.updated_by_merge", "wi", data)); err != nil {
			res.Warnings = append(res.Warnings, "target item event: "+err.Error())
		}
	}
	if res.TargetWorktreePath != "" && res.TargetAdvanced {
		branch, branchErr := workspacecore.GitOperations(targetSlot).CurrentBranch(durableCtx)
		head, headErr := workspacecore.GitOperations(targetSlot).Head(durableCtx)
		if branchErr != nil || headErr != nil || branch != target || head != final {
			return res, fmt.Errorf("target published at %s; target moved again, checkout synchronization skipped", final)
		}
		if err := workspacecore.GitOperations(targetSlot).EnsureNoOperationInProgress(durableCtx, "synchronize merged target"); err != nil {
			return res, fmt.Errorf("target published at %s; target synchronization skipped: %w", final, err)
		}
		if err := workspacecore.GitOperations(targetSlot).UpdateIndexRefresh(durableCtx); err != nil {
			res.Warnings = append(res.Warnings, "target index refresh: "+err.Error())
		}
		if err := workspacecore.GitOperations(targetSlot).ReadTreeMergeUpdate(durableCtx, res.TargetOldSHA, final); err != nil {
			return res, fmt.Errorf("target published at %s; target checkout synchronization failed: %w", final, err)
		}
		if _, err := targetSlot.Import(durableCtx); err != nil {
			return res, fmt.Errorf("target published at %s; target import failed: %w", final, err)
		}
		res.TargetSynced = true
		if res.TargetManagedWorkItemID != "" && res.TargetManagedWorkItemID != m.ID {
			data := map[string]any{"source_item_id": m.ID, "target_branch": target, "old_sha": res.TargetOldSHA, "new_sha": final}
			if err := a.Store.AppendEvent(durableCtx, res.TargetManagedWorkItemID, model.NewEvent(a.now(), "checkout.updated_by_merge", "wi", data)); err != nil {
				res.Warnings = append(res.Warnings, "target item event: "+err.Error())
			}
		}
	}
	a.appendMergeEvent(durableCtx, m.ID, "merge.completed", mergeEventData(res, "", ""), &res)
	return res, nil
}

type mergeInput struct {
	reviewcore.Revision
	CapturedHead    string
	ClaimID         string
	ClaimGeneration uint64
}

// refreshCloneBeforeMerge imports into the item's clone slot, if it has one.
func (a *App) refreshCloneBeforeMerge(ctx context.Context, opts ResolveOptions) error {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil || !workspacecore.IsClone(m) {
		return nil
	}
	m, operation, err := a.lockItemOperation(ctx, ResolveOptions{Selector: m.ID})
	if err != nil {
		return err
	}
	defer operation.Release()
	_, err = a.refreshLockedCloneSlot(ctx, m.ID)
	return err
}

// cloneItemForBranch finds the active item, other than except, whose clone
// slot has branch checked out.
func (a *App) cloneItemForBranch(repository, branch, except string) (model.Manifest, bool, error) {
	items, errs := a.Store.ListManifests()
	if len(errs) > 0 {
		return model.Manifest{}, false, errs[0]
	}
	for _, item := range items {
		if item.ID == except || item.Repository.ID != repository || !workspacecore.IsClone(item) {
			continue
		}
		if expectedCheckoutBranch(item) == branch {
			return item, true, nil
		}
	}
	return model.Manifest{}, false, nil
}

func (a *App) ensureMergeClean(ctx context.Context, m model.Manifest) error {
	changes, err := a.uncommittedChanges(ctx, m)
	if err != nil {
		return err
	}
	if len(changes.Files) > 0 {
		return fmt.Errorf("checkout changed during merge; target unchanged")
	}
	return nil
}

func (a *App) ensureMergeIdle(ctx context.Context, item string, byOwnAgent bool) error {
	if a.ReviewCaptures != nil && a.ReviewCaptures.Capturing(item) {
		return fmt.Errorf("code capture is in progress; wait for capture to finish before merging")
	}
	if byOwnAgent {
		return nil
	}
	runtime, err := a.AgentRuntimeStatus(ctx, ResolveOptions{Selector: item})
	if err != nil {
		return err
	}
	if runtime.Online && a.AgentBusy(ctx, item) {
		return fmt.Errorf("agent is busy running a turn; wait for it to finish before merging, or have the agent request the merge with wi merge --request")
	}
	return nil
}
func (a *App) captureMergeInput(ctx context.Context, opts MergeOptions) (mergeInput, error) {
	m, err := a.ResolveItem(ctx, ResolveOptions{Selector: opts.Selector, CWD: opts.CWD, Env: opts.Env})
	if err != nil {
		return mergeInput{}, err
	}
	if m.Repository.ID == "" {
		return mergeInput{}, fmt.Errorf("merge requires an item in a registered repository")
	}
	if m.State != model.StateActive || m.Checkout.Claim == nil {
		return mergeInput{}, fmt.Errorf("merge requires an active item with a checkout")
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return mergeInput{}, err
	}
	branch, err := workspacecore.GitOperations(slot).CurrentBranch(ctx)
	if err != nil {
		return mergeInput{}, err
	}
	if branch != expectedCheckoutBranch(m) {
		return mergeInput{}, fmt.Errorf("checkout branch mismatch: expected %s, found %s", expectedCheckoutBranch(m), branch)
	}
	if err := a.ensureMergeIdle(ctx, m.ID, opts.ByOwnAgent); err != nil {
		return mergeInput{}, err
	}
	id, err := model.NewID()
	if err != nil {
		return mergeInput{}, err
	}
	claim := m.Checkout.Claim
	var selected reviewcore.Revision
	if opts.RevisionID != "" {
		state, err := a.ReviewRecords.LoadReview(ctx, m.ID)
		if err != nil {
			return mergeInput{}, err
		}
		for _, revision := range state.Revisions {
			if revision.ID == opts.RevisionID {
				selected = revision
				break
			}
		}
		if selected.ID == "" {
			return mergeInput{}, fmt.Errorf("review revision %s not found", opts.RevisionID)
		}
	}
	result, err := a.CaptureCheckpoint(ctx, CheckpointOptions{ResolveOptions: ResolveOptions{Selector: m.ID}, CaptureID: id, ClaimID: claim.ID, ClaimGeneration: claim.Generation, Trigger: "merge"})
	if err != nil {
		return mergeInput{}, err
	}
	if selected.ID != "" {
		if result.Revision.Tree != selected.Tree {
			return mergeInput{}, fmt.Errorf("checkout content differs from revision %s; target unchanged", selected.ID)
		}
		return mergeInput{Revision: selected, CapturedHead: result.Head, ClaimID: claim.ID, ClaimGeneration: claim.Generation}, nil
	}
	// Unchanged content merges the revision that holds it, and its verdicts.
	return mergeInput{Revision: result.Revision, CapturedHead: result.Head, ClaimID: claim.ID, ClaimGeneration: claim.Generation}, nil
}

func (a *App) appendMergeEvent(ctx context.Context, itemID, eventType string, data map[string]any, res *MergeResult) {
	if err := a.Store.AppendEvent(ctx, itemID, model.NewEventFrom(ctx, a.now(), eventType, data)); err != nil {
		res.Warnings = append(res.Warnings, "could not append "+eventType+" event: "+err.Error())
	}
}

func mergeEventData(res MergeResult, stage, failure string) map[string]any {
	data := map[string]any{
		"source_branch": res.SourceBranch, "source_path": res.SourcePath, "source_old_sha": res.SourceOldSHA,
		"source_new_sha": res.SourceNewSHA, "target_branch": res.TargetBranch, "target_old_sha": res.TargetOldSHA,
		"target_new_sha": res.SourceNewSHA, "target_worktree_path": res.TargetWorktreePath,
		"not_what_was_reviewed": res.NotWhatWasReviewed,
		"rebased":               res.Rebased, "target_advanced": res.TargetAdvanced, "target_synced": res.TargetSynced,
	}
	if stage != "" {
		data["failure_stage"] = stage
	}
	if failure != "" {
		data["error"] = failure
	}
	return data
}

func overlappingPaths(dirty, incoming []string) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, dirtyPath := range dirty {
		dirtyPath = filepath.ToSlash(filepath.Clean(dirtyPath))
		for _, incomingPath := range incoming {
			incomingPath = filepath.ToSlash(filepath.Clean(incomingPath))
			if dirtyPath == incomingPath || strings.HasPrefix(dirtyPath, incomingPath+"/") || strings.HasPrefix(incomingPath, dirtyPath+"/") {
				if !seen[dirtyPath] {
					seen[dirtyPath] = true
					result = append(result, dirtyPath)
				}
				break
			}
		}
	}
	sort.Strings(result)
	return result
}
