package app

import (
	"context"
	"fmt"
	"strings"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
)

// CommitWorkItemWorkspace retains checkout changes before a later release.
// It shares the resource-operation lock with all other workspace mutations.
func (a *App) CommitWorkItemWorkspace(ctx context.Context, opts ResolveOptions, message string) (string, []string, error) {
	return a.CommitItemCheckout(ctx, opts, CommitOptions{Message: message})
}

// CommitOptions say how the checkout's changes are committed. Amend folds
// them into the branch's last commit instead, and with a message rewords it;
// the last commit must be the item's own, not one its upstream already has.
// A busy agent refuses either: an idle one keeps running.
type CommitOptions struct {
	Message   string
	Amend     bool
	AllowIdle bool
}

// CommitItemCheckout commits, or amends, the item's checkout.
func (a *App) CommitItemCheckout(ctx context.Context, opts ResolveOptions, commit CommitOptions) (string, []string, error) {
	message := commit.Message
	m, operation, err := a.lockItemOperation(ctx, opts)
	if err != nil {
		return "", nil, err
	}
	defer operation.Release()
	if m.Checkout.Claim == nil {
		return "", nil, fmt.Errorf("item has no workspace claim")
	}
	runtime, err := a.AgentRuntimeStatus(ctx, ResolveOptions{Selector: m.ID})
	if err != nil {
		return "", nil, err
	}
	if runtime.Online && !commit.AllowIdle {
		return "", nil, fmt.Errorf("agent is still running")
	}
	if runtime.Online && a.AgentBusy(ctx, m.ID) {
		return "", nil, apperr.Preconditionf("agent is busy running a turn; wait for it to finish before committing")
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return "", nil, err
	}
	status, err := slot.Status(ctx)
	branch := status.Git.CurrentBranch
	if err == nil {
		err = status.Git.BranchError
	}
	if err != nil {
		return "", nil, err
	}
	expected := m.Checkout.Specification.Branch
	if branch != expected && commit.Amend {
		return "", nil, workspacecore.BranchMismatch(expected, branch)
	}
	removed, err := a.removeAttachedCopies(ctx, m)
	if err != nil {
		return "", removed, err
	}
	status, err = slot.Status(ctx)
	if err == nil {
		err = status.Git.StatusError
	}
	if err != nil {
		return "", removed, err
	}
	// Wi commits only to the item's branch. A clean checkout on another
	// branch has nothing to commit: releasing it keeps that branch.
	if branch != expected {
		if status.Git.Dirty {
			return "", removed, workspacecore.UncommittedElsewhere(expected, branch)
		}
		return "", removed, nil
	}
	var head string
	if commit.Amend {
		// Rewording alone needs no changes.
		if !status.Git.Dirty && message == "" {
			return "", removed, nil
		}
		if err := a.requireOwnLastCommit(ctx, m, slot); err != nil {
			return "", removed, err
		}
		head, err = workspacecore.GitOperations(slot).AmendAll(ctx, message)
	} else {
		if !status.Git.Dirty {
			return "", removed, nil
		}
		if message == "" {
			message = "wi: retain workspace changes"
		}
		head, err = workspacecore.GitOperations(slot).CommitAll(ctx, message)
	}
	if err != nil {
		return head, removed, err
	}
	// A clone's commit reaches the store by export.
	exported, err := slot.Export(ctx)
	if err != nil {
		return head, removed, fmt.Errorf("committed %s in the slot; export failed: %w", head, err)
	}
	if exported.Behind {
		removed = append(removed, "the item's branch has commits the slot lacks; the commit stays in the slot until it is rebased onto origin/self")
		return head, removed, nil
	}
	if workspacecore.IsClone(m) && exported.Head != "" {
		// The commit the store received, not the one the slot named.
		head = exported.Head
	}
	return head, removed, nil
}

// requireOwnLastCommit refuses to amend a commit the item's upstream already
// has, such as the one the item started from or one merged as it was: only
// the item's own commits are rewritten.
func (a *App) requireOwnLastCommit(ctx context.Context, m model.Manifest, slot workspacecore.Slot) error {
	head, err := workspacecore.GitOperations(slot).Head(ctx)
	if err != nil {
		return err
	}
	base, err := a.ItemUpstreamBase(ctx, m)
	if err != nil {
		return err
	}
	g, root := a.storeGit(), m.Repository.OperationalRoot()
	// A commit the store lacks was made in the slot since its last export:
	// the upstream cannot have it.
	if _, err := g.RevParse(ctx, root, head+"^{commit}"); err != nil {
		return nil
	}
	landed, err := g.IsAncestor(ctx, root, head, base)
	if err != nil {
		return err
	}
	if landed {
		return apperr.Preconditionf("the last commit is already on %s, so it is not the item's to amend; commit instead", strings.TrimPrefix(base, "refs/heads/"))
	}
	return nil
}
