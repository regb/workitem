package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
)

// Moving an item to another placement releases its slot and claims one
// there. Its commits are on its branch; its uncommitted changes travel as a
// commit on the checkout's head, kept in the store under the item's moved
// ref and named by the manifest until a checkout has them again. Whatever
// interrupts a move, the item's next claim finishes it. Ignored files stay
// behind, and what was staged comes back unstaged.

const moveGit = `g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false "$@"; }
`

// setAsideScript commits a worktree's changes, tracked and untracked, on
// its HEAD without moving anything, and prints the commit; nothing when
// there are none.
const setAsideScript = `set -e
` + moveGit + `dir=$(g rev-parse --absolute-git-dir)
index="$dir/wi-move-index-$$"
trap 'rm -f "$index" "$index.lock"' EXIT
if [ -f "$dir/index" ]; then cp "$dir/index" "$index"; fi
head=$(g rev-parse --verify "HEAD^{commit}")
GIT_INDEX_FILE="$index" g add -A -- .
tree=$(GIT_INDEX_FILE="$index" g write-tree)
if [ "$tree" = "$(g rev-parse "$head^{tree}")" ]; then exit 0; fi
echo "wi: uncommitted changes of a moved item" | g -c commit.gpgsign=false commit-tree "$tree" -p "$head"`

// A nested repository of its own is not in the commit: clean, given one -f,
// leaves it, and the release then refuses.
const discardScript = `set -e
` + moveGit + `g reset -q --hard
g clean -q -f -d`

const detachScript = moveGit + `g checkout -q --detach`

// restoreScript exits with 3 when the changes do not apply, leaving the
// checkout as it was.
const restoreScript = moveGit + `if g cherry-pick --no-commit "$1" >&2; then g reset -q; else g reset -q --merge; exit 3; fi`

const restoreRefused = 3

// moveSlot is the slot a move's Git runs in: a worktree's on the host, as
// wi's other Git there does, a clone's in the slot.
func (s *Service) moveSlot(m model.Manifest) Slot {
	slot := s.slot(m)
	if direct, ok := slot.(*directSlot); ok {
		return direct.host
	}
	return slot
}

func runMoveScript(ctx context.Context, slot Slot, script string, args ...string) (int, string, error) {
	var stdout, stderr limitedWriter
	stdout.limit, stderr.limit = 1<<10, 16<<10
	env := slotGitEnvironment("GIT_AUTHOR_NAME=Wi checkpoint", "GIT_AUTHOR_EMAIL=wi@localhost", "GIT_COMMITTER_NAME=Wi checkpoint", "GIT_COMMITTER_EMAIL=wi@localhost")
	code, err := slot.Exec(ctx, ExecRequest{Argv: append([]string{"sh", "-c", script, "sh"}, args...), Environment: env, Explicit: beyondInherited(env), Stdout: &stdout, Stderr: &stderr})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return code, "", err
	}
	if code != 0 {
		return code, "", errors.New(string(bytes.TrimSpace([]byte(stderr.String()))))
	}
	return 0, strings.TrimSpace(stdout.String()), nil
}

// Unseeded reports a clone claim whose slot never got its checkout: there
// is no work in it.
func (s *Service) Unseeded(ctx context.Context, m model.Manifest) (bool, error) {
	if !IsClone(m) {
		return false, nil
	}
	base, err := s.cloneGit().StoreRef(ctx, m.Repository.OperationalRoot(), gitpkg.SlotNamespace(m.ID, m.Checkout.Claim.Generation).Base())
	return base == "", err
}

// SetAside takes the checkout's uncommitted changes out of it, for
// RestoreMoved to put into the item's next checkout, and leaves it clean to
// release. With force, a clone slot that cannot be reached is left alone,
// and its latest export stands in for its changes.
func (s *Service) SetAside(ctx context.Context, m model.Manifest, force bool) (model.Manifest, []string, error) {
	// What an earlier move still has to restore belongs with the rest.
	m, warnings, err := s.RestoreMoved(ctx, m)
	if err != nil {
		if force && IsClone(m) {
			return m, append(warnings, err.Error()), nil
		}
		return m, warnings, err
	}
	commit, reached, more, err := s.uncommittedWork(ctx, m, force)
	warnings = append(warnings, more...)
	if err != nil || commit == "" {
		return m, warnings, err
	}
	store := m.Repository.OperationalRoot()
	if err := s.cloneGit().UpdateStoreRefs(ctx, store, []gitpkg.RefUpdate{{Ref: gitpkg.MovedRef(m.ID), New: commit}}); err != nil {
		return m, warnings, fmt.Errorf("keep uncommitted changes: %w", err)
	}
	m.Checkout.MovedWork = commit
	m.UpdatedAt = s.now()
	if err := s.store.SaveManifest(ctx, m); err != nil {
		return m, warnings, err
	}
	if !reached {
		return m, warnings, nil
	}
	if _, _, err := runMoveScript(ctx, s.moveSlot(m), discardScript); err != nil {
		return m, warnings, fmt.Errorf("clean the checkout after keeping its changes: %w", err)
	}
	return m, warnings, nil
}

// uncommittedWork commits the checkout's changes on its head, in the store,
// changing nothing else. reached is false when the slot was not.
func (s *Service) uncommittedWork(ctx context.Context, m model.Manifest, force bool) (commit string, reached bool, warnings []string, err error) {
	if !IsClone(m) {
		slot := s.moveSlot(m)
		git := GitOperations(slot)
		if err := git.EnsureNoOperationInProgress(ctx, "move"); err != nil {
			return "", true, nil, err
		}
		current, err := git.CurrentBranch(ctx)
		if err != nil {
			return "", true, nil, err
		}
		if branch := ExpectedBranch(m); current != branch {
			return "", true, nil, fmt.Errorf("checkout is on %s, not the item's branch; run `git switch %s` in it, then move the item", checkedOut(current), branch)
		}
		_, commit, err = runMoveScript(ctx, slot, setAsideScript)
		if err != nil {
			return "", true, nil, fmt.Errorf("keep uncommitted changes: %w", err)
		}
		return commit, true, nil, nil
	}
	slot, err := s.cloneSlotOf(m)
	if err != nil {
		return "", false, nil, err
	}
	err = GitOperations(slot).EnsureNoOperationInProgress(ctx, "move")
	var exported ExportResult
	if err == nil {
		exported, err = slot.Export(ctx)
	}
	if err == nil && exported.Behind {
		return "", true, nil, fmt.Errorf("the item's branch has commits the slot lacks; rebase onto origin/self in the slot and retry")
	}
	if err != nil {
		if !force {
			return "", false, nil, err
		}
		warnings = append(warnings, "could not read the slot: "+err.Error())
		if exported, err = slot.LatestExport(ctx); err != nil {
			return "", false, warnings, err
		}
		if exported.Snapshot != "" {
			warnings = append(warnings, "moved its work as of "+exported.Time.Format(time.RFC3339))
		}
	} else {
		reached = true
	}
	if len(exported.Changes) == 0 {
		return "", reached, warnings, nil
	}
	return exported.Snapshot, reached, warnings, nil
}

// RestoreMoved puts the changes a move set aside into the item's checkout,
// uncommitted. Changes that no longer apply, the branch having moved on,
// are kept in the store and a warning names them.
func (s *Service) RestoreMoved(ctx context.Context, m model.Manifest) (model.Manifest, []string, error) {
	commit := m.Checkout.MovedWork
	if commit == "" || m.Checkout.Claim == nil {
		return m, nil, nil
	}
	const slotRef = "refs/wi/moved"
	slot, git, store := s.moveSlot(m), s.cloneGit(), m.Repository.OperationalRoot()
	if clone, ok := slot.(*cloneSlot); ok {
		if _, err := clone.sendRefs(ctx, []refPair{{Source: commit, Target: slotRef}}); err != nil {
			return m, nil, fmt.Errorf("bring uncommitted changes: %w", err)
		}
	}
	var warnings []string
	code, _, err := runMoveScript(ctx, slot, restoreScript, commit)
	if code == restoreRefused {
		pin := gitpkg.PinRef(commit)
		if err := git.KeepCommit(ctx, store, pin, commit); err != nil {
			return m, nil, err
		}
		warnings = append(warnings, fmt.Sprintf("the uncommitted changes the item had before it moved do not apply to its checkout; they are kept in the store under %s: %v", pin, err))
	} else if err != nil {
		return m, nil, fmt.Errorf("restore uncommitted changes: %w", err)
	}
	m.Checkout.MovedWork = ""
	m.UpdatedAt = s.now()
	if err := s.store.SaveManifest(ctx, m); err != nil {
		return m, warnings, err
	}
	if clone, ok := slot.(*cloneSlot); ok && code == 0 {
		_ = clone.run(ctx, false, []string{"git", "update-ref", "-d", slotRef}, slotGitEnvironment(), nil, nil)
	}
	if err := git.DeleteStoreRef(ctx, store, gitpkg.MovedRef(m.ID)); err != nil {
		warnings = append(warnings, "could not remove "+gitpkg.MovedRef(m.ID)+": "+err.Error())
	}
	return m, warnings, nil
}
