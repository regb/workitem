package app

import (
	"context"
	"fmt"
	"strings"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/apperr"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/lock"
	"github.com/regb/workitem/internal/model"
)

// cloneOptions is what clone slots need from the application: the file
// helper (this executable, which a slot on this host can run) and the
// item's upstream, which the slot sees as origin/upstream.
func (a *App) cloneOptions() workspacecore.CloneOptions {
	o := workspacecore.CloneOptions{Upstream: a.ItemUpstreamBase, SlotHelper: a.slotHelper}
	if self := strings.TrimSpace(a.SelfPath); self != "" {
		o.Helper = []string{self}
	}
	return o
}

// slotHelper is the file helper of a relayed slot: the slot's copy of wi.
func (a *App) slotHelper(ctx context.Context, slot workspacecore.Slot, placement *model.Placement) ([]string, error) {
	binary, err := a.ensureSlotBinary(ctx, slot, placement)
	if err != nil {
		return nil, err
	}
	return []string{binary}, nil
}

// storeGit runs the configured Git on an owned store.
func (a *App) storeGit() gitpkg.Client {
	if configured, ok := a.Git.(interface{ Executable() string }); ok {
		return gitpkg.New(configured.Executable())
	}
	return gitpkg.New("git")
}

// Notices to an item's agent about its clone slot.
const (
	SlotNoticeBehind   = "slot_behind"
	SlotNoticeUpstream = "slot_upstream"
	SlotNoticeLost     = "slot_lost"
)

// slotWasLost tells an item's agent that its next checkout is not the one it
// worked in.
func (a *App) slotWasLost(ctx context.Context, m model.Manifest, lost workspacecore.SlotLost) {
	a.slotNotice(ctx, m.ID, SlotNoticeLost, fmt.Sprintf("wi notice: %s. Files you had changed or made since your last commit, and what you had running, are gone: look at your checkout before you go on.", lost))
}

func (a *App) slotNotice(ctx context.Context, item, kind, text string) {
	if a.SlotNotice != nil {
		a.SlotNotice(ctx, item, kind, text)
	}
}

// SlotBehindNotice tells an agent that its branch moved in the store.
func SlotBehindNotice(branch string) string {
	return fmt.Sprintf("wi notice: your item's branch %s has commits your checkout does not, merged into it in the store. Your own commits are kept, but they reach the branch only once your checkout contains the store's head: run `git rebase origin/self` in your checkout.", branch)
}

// refreshCloneSlot imports the store's branches into an item's clone slot,
// without waiting for its operation lock: a busy item is refreshed by its
// own next operation. It reports whether the slot was refreshed.
func (a *App) refreshCloneSlot(ctx context.Context, item string) (bool, error) {
	operation, err := lock.TryAcquire(a.Store.LockPath(item) + ".operation")
	if err != nil {
		return false, nil
	}
	defer operation.Release()
	return a.refreshLockedCloneSlot(ctx, item)
}

// refreshLockedCloneSlot imports into an item whose operation lock the
// caller holds. A slot left behind its branch tells its agent.
func (a *App) refreshLockedCloneSlot(ctx context.Context, item string) (bool, error) {
	m, err := a.ResolveItem(ctx, ResolveOptions{Selector: item})
	if err != nil || m.State != model.StateActive || !workspacecore.IsClone(m) || workspacecore.SlotDestroying(m) {
		return false, err
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return false, err
	}
	imported, err := slot.Import(ctx)
	if err != nil {
		return false, err
	}
	if imported.Behind {
		a.slotNotice(ctx, m.ID, SlotNoticeBehind, SlotBehindNotice(expectedCheckoutBranch(m)))
	}
	return true, nil
}

// RefreshCloneUpstreams refreshes the clone slots that see branch: those
// whose upstream or integration branch it is. An empty branch refreshes
// every clone slot of the repository, after a repository synchronization.
// It returns warnings for slots that could not be refreshed.
func (a *App) RefreshCloneUpstreams(ctx context.Context, repositoryID, branch string) []string {
	items, _ := a.Store.ListManifests()
	var warnings []string
	for _, m := range items {
		if ctx.Err() != nil {
			warnings = append(warnings, "refresh of clone slots stopped: "+ctx.Err().Error())
			break
		}
		if m.State != model.StateActive || !workspacecore.IsClone(m) || repositoryID != "" && m.Repository.ID != repositoryID {
			continue
		}
		if branch != "" && expectedCheckoutBranch(m) == branch {
			continue
		}
		if branch != "" && m.Repository.IntegrationBranch != branch {
			upstream, err := a.ItemUpstreamBase(ctx, m)
			if err != nil || upstream != "refs/heads/"+branch {
				continue
			}
		}
		if _, err := a.refreshCloneSlot(ctx, m.ID); err != nil {
			warnings = append(warnings, fmt.Sprintf("refresh slot of %s: %v", m.ID, err))
		}
	}
	return warnings
}

// RefreshCloneSlot refreshes one item's clone slot, as after a merge request
// of it was refused for a conflict: origin/upstream then has the target.
func (a *App) RefreshCloneSlot(ctx context.Context, item string) error {
	_, err := a.refreshCloneSlot(ctx, item)
	return err
}

// afterCloneExport follows an export of item's slot whose head was head: the
// item's branch either holds it, and the slots that see the branch are
// refreshed, or the fence kept it out, and the agent is told to rebase.
func (a *App) afterCloneExport(ctx context.Context, m model.Manifest, previous, head string) {
	branch := expectedCheckoutBranch(m)
	current, err := a.storeGit().StoreRef(ctx, m.Repository.OperationalRoot(), "refs/heads/"+branch)
	if err != nil || head == "" {
		return
	}
	if current != head {
		if refreshed, err := a.refreshCloneSlot(ctx, m.ID); err == nil && !refreshed {
			a.slotNotice(ctx, m.ID, SlotNoticeBehind, SlotBehindNotice(branch))
		}
		return
	}
	if head != previous {
		a.RefreshCloneUpstreams(ctx, m.Repository.ID, branch)
	}
}

// CopyBaseFromCheckout makes commit, a full commit ID an item is about to
// be created from in repository, available in the repository's store when
// only the checkout of item, the caller's own, has it. Only a clone slot
// needs this: a worktree shares the store's objects. The slot sends the
// commit as a checked bundle, which the store keeps under the commit's pin
// ref. A commit the store has, or one that is not a full ID, is left to the
// store to resolve; so is any caller whose checkout is not a clone slot of
// that repository. It reports whether it copied the commit.
func (a *App) CopyBaseFromCheckout(ctx context.Context, item, repository, commit string) (bool, error) {
	if item == "" || !gitpkg.ValidCommitSHA(commit) {
		return false, nil
	}
	m, err := a.Store.LoadManifest(item)
	if err != nil || m.Repository.ID != repository || m.State != model.StateActive || !workspacecore.IsClone(m) || workspacecore.SlotDestroying(m) {
		return false, err
	}
	has := func() (bool, error) {
		found, err := gitpkg.New("git").StoreHasCommits(ctx, m.Repository.OperationalRoot(), []string{commit})
		return found[commit], err
	}
	if found, err := has(); err != nil || found {
		return false, err
	}
	operation, err := lock.AcquireOperation(ctx, a.Store.LockPath(item))
	if err != nil {
		return false, err
	}
	defer operation.Release()
	if m, err = a.Store.LoadManifest(item); err != nil {
		return false, err
	}
	if m.State != model.StateActive || !workspacecore.IsClone(m) || workspacecore.SlotDestroying(m) {
		return false, apperr.Preconditionf("copy base %s: the checkout of item %s was released meanwhile", commit, item)
	}
	if found, err := has(); err != nil || found {
		return false, err
	}
	fail := func(err error) error {
		return apperr.Preconditionf("copy base %s from the clone slot of item %s into the store: %v", commit, item, err)
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return false, fail(err)
	}
	exporter, ok := slot.(workspacecore.CommitExporter)
	if !ok {
		return false, nil
	}
	if err := exporter.ExportCommit(ctx, commit); err != nil {
		return false, fail(err)
	}
	return true, nil
}
