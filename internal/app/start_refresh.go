package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/coordinator"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/lock"
	"github.com/regb/workitem/internal/model"
)

// StartRefreshResult records the original base separately from the actual start.
type StartRefreshResult struct {
	From     string
	To       string
	Distance int
	Warnings []string
}

func (r StartRefreshResult) Message() string {
	if r.From == r.To {
		return ""
	}
	return fmt.Sprintf("This item was refreshed from %s to upstream commit %s (%d commits newer). Its description may describe older code.", r.From, r.To, r.Distance)
}

type startRefreshGit interface {
	RevParse(context.Context, string, string) (string, error)
	IsAncestor(context.Context, string, string, string) (bool, error)
	UpdateRef(context.Context, string, string, string, string, string) error
	TargetWorktreeForBranch(context.Context, string, string) (*gitpkg.WorktreeInfo, error)
	AheadBehind(context.Context, string, string, string) (int, int, error)
}

// RefreshItemStart only fast-forwards a branch still at its immutable base.
// It creates an absent branch before workspace allocation, which then reuses it.
func (a *App) RefreshItemStart(ctx context.Context, opts ResolveOptions) (result StartRefreshResult, resultErr error) {
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return result, err
	}
	defer operation.Release()
	if a.ReviewCaptures != nil && a.ReviewCaptures.Capturing(m.ID) {
		return result, fmt.Errorf("code capture is in progress; wait for capture to finish before refreshing")
	}
	runtime, err := a.AgentRuntimeStatus(ctx, ResolveOptions{Selector: m.ID})
	if err != nil {
		return result, err
	}
	if runtime.Online && a.AgentBusy(ctx, m.ID) {
		return result, fmt.Errorf("agent is busy running a turn; wait for it to finish before refreshing")
	}
	g, ok := a.Git.(startRefreshGit)
	if !ok {
		return result, fmt.Errorf("configured Git adapter does not support start refresh")
	}
	branch, err := a.ItemUpstreamBranch(ctx, m, false)
	if err != nil {
		return result, err
	}
	root := m.Repository.OperationalRoot()
	// Like merge, only the integration branch has a repository remote to sync.
	if m.Repository.ID != "" && branch == m.Repository.IntegrationBranch {
		client := a.coordinatorClient()
		var source coordinator.RepositorySourceResult
		err := client.Call(ctx, coordinator.MethodRepositorySource, coordinator.RepositorySourceRequest{Selector: m.Repository.ID, MetadataOnly: true, ObserveUpstream: true}, &source)
		if err != nil {
			return result, err
		}
		if source.PendingSync {
			return result, fmt.Errorf("finish or abort pending repository reconciliation before refreshing")
		}
		if source.Repository.UpstreamError != "" {
			result.Warnings = append(result.Warnings, "upstream synchronization unavailable; using local integration branch: "+source.Repository.UpstreamError)
		} else if source.Repository.Upstream != nil {
			synced, err := client.SyncRepository(ctx, coordinator.RepositorySyncRequest{Selector: m.Repository.ID})
			if err != nil {
				result.Warnings = append(result.Warnings, "upstream synchronization failed; using local integration branch: "+err.Error())
			} else {
				result.Warnings = append(result.Warnings, "synchronized integration branch from remote at "+synced.LocalSHA)
			}
		} else {
			result.Warnings = append(result.Warnings, "no remote upstream configured; using local integration branch")
		}
	} else {
		result.Warnings = append(result.Warnings, "using local upstream head; repository remote synchronization does not apply to this upstream")
	}
	guard, err := lock.Acquire(ctx, gitpkg.IntegrationLockPath(root))
	if err != nil {
		return result, err
	}
	defer guard.Release()
	base, err := a.ItemUpstreamBase(ctx, m)
	if err != nil {
		return result, err
	}
	result.From = m.Repository.CreatedFromCommit
	result.To, err = g.RevParse(ctx, root, base)
	if err != nil {
		return result, err
	}
	ref := "refs/heads/" + m.Checkout.Specification.Branch
	exists, err := a.Git.BranchExists(ctx, root, m.Checkout.Specification.Branch)
	if err != nil {
		return result, err
	}
	old := strings.Repeat("0", len(result.To))
	if exists {
		old, err = g.RevParse(ctx, root, ref)
		if err != nil {
			return result, err
		}
		if old != result.From {
			_, own, err := g.AheadBehind(ctx, root, result.From, old)
			if err != nil {
				return result, err
			}
			return result, fmt.Errorf("branch is no longer at its recorded start and has %d commits of its own; rebase instead", own)
		}
	}
	ancestor, err := g.IsAncestor(ctx, root, result.From, result.To)
	if err != nil {
		return result, err
	}
	if !ancestor {
		return result, fmt.Errorf("recorded start %s is not on the upstream's history; refreshing would discard what it was based on; set the upstream with wi edit --upstream if that is where it should follow", result.From)
	}
	_, result.Distance, err = g.AheadBehind(ctx, root, result.From, result.To)
	if err != nil {
		return result, err
	}
	target, err := g.TargetWorktreeForBranch(ctx, root, m.Checkout.Specification.Branch)
	if err != nil {
		return result, err
	}
	var slot workspacecore.Slot
	if target != nil {
		slot, err = a.workspaceSlots().Slot(ctx, m)
		if err != nil {
			return result, err
		}
		targetInfo, targetErr := os.Stat(target.Path)
		slotInfo, slotErr := os.Stat(slot.HostPath())
		if m.Checkout.Claim == nil || targetErr != nil || slotErr != nil || !os.SameFile(targetInfo, slotInfo) {
			return result, fmt.Errorf("item branch is checked out outside its claimed workspace")
		}
		if err := workspacecore.GitOperations(slot).EnsureNoOperationInProgress(ctx, "refresh start"); err != nil {
			return result, err
		}
		if err := workspacecore.GitOperations(slot).EnsureClean(ctx); err != nil {
			return result, err
		}
	}
	// A clone slot shares no refs with the store: its commits are exported
	// first, and it receives the refreshed start by import.
	var clone workspacecore.Slot
	if workspacecore.IsClone(m) {
		clone, err = a.workspaceSlots().Slot(ctx, m)
		if err != nil {
			return result, err
		}
		if err := workspacecore.GitOperations(clone).EnsureNoOperationInProgress(ctx, "refresh start"); err != nil {
			return result, err
		}
		if err := workspacecore.GitOperations(clone).EnsureClean(ctx); err != nil {
			return result, err
		}
		exported, err := clone.Export(ctx)
		if err != nil {
			return result, err
		}
		if exported.Behind || exported.Head != old {
			return result, fmt.Errorf("branch has commits of its own in the slot; rebase instead")
		}
	}
	if err := g.UpdateRef(ctx, root, ref, result.To, old, "wi start --refresh"); err != nil {
		return result, err
	}
	// Preserve the durable branch update even if the request was cancelled or
	// a later checkout update fails.
	durableCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := a.Store.AppendEvent(durableCtx, m.ID, model.NewEventFrom(ctx, a.now(), "work_item.start_refreshed", map[string]any{"created_from_commit": result.From, "started_from_commit": result.To, "distance": result.Distance, "upstream": base, "synchronization": result.Warnings})); err != nil {
		return result, fmt.Errorf("branch refreshed to %s; recording start failed: %w", result.To, err)
	}
	if clone != nil && old != result.To {
		imported, err := clone.Import(durableCtx)
		if err != nil {
			return result, fmt.Errorf("branch refreshed to %s; slot import failed, work preserved: %w", result.To, err)
		}
		if imported.Behind {
			return result, fmt.Errorf("branch refreshed to %s; the slot moved meanwhile and is left behind it: rebase onto origin/self", result.To)
		}
	}
	if target != nil && old != result.To {
		if err := workspacecore.GitOperations(slot).ReadTreeMergeUpdate(durableCtx, old, result.To); err != nil {
			return result, fmt.Errorf("branch refreshed to %s; checkout synchronization failed, work preserved: %w", result.To, err)
		}
	}
	return result, nil
}
