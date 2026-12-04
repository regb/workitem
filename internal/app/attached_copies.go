package app

import (
	"context"

	"fmt"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"strings"

	"github.com/regb/workitem/internal/itemnotes"
	"github.com/regb/workitem/internal/model"
)

// attachedCopy is an untracked file unchanged since it was attached under Name.
type attachedCopy struct{ File, Name string }

func (a *App) attachedCopies(ctx context.Context, m model.Manifest) ([]attachedCopy, []string, error) {
	if !m.Checkout.Present() || m.Checkout.Claim == nil || a.Git == nil {
		return nil, nil, nil
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return nil, nil, err
	}
	untracked, err := workspacecore.GitOperations(slot).UntrackedFiles(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list untracked files: %w", err)
	}
	notes, err := itemnotes.Read(a.Store.ItemDir(m.ID))
	if err != nil {
		return nil, nil, fmt.Errorf("read item notes: %w", err)
	}
	latest := map[string]itemnotes.Attachment{}
	for _, note := range notes {
		if attached := note.Attachment; attached != nil && attached.Path != "" && itemnotes.ValidPath(attached.Path) == nil {
			latest[attached.Path] = *attached
		}
	}
	copies, rest := []attachedCopy{}, []string{}
	for _, file := range untracked {
		attached, ok := latest[file]
		same := false
		if ok {
			if same, err = slot.AttachedCopyMatches(ctx, file, attached.Size, attached.SHA256); err != nil {
				return nil, nil, err
			}
		}
		if same {
			copies = append(copies, attachedCopy{File: file, Name: attached.Name})
		} else {
			rest = append(rest, file)
		}
	}
	return copies, rest, nil
}

// removeAttachedCopies removes only unchanged attachment copies. The attachment
// retains their content; edited files remain uncommitted changes.
func (a *App) removeAttachedCopies(ctx context.Context, m model.Manifest) ([]string, error) {
	copies, _, err := a.attachedCopies(ctx, m)
	if err != nil || len(copies) == 0 {
		return nil, err
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return nil, err
	}
	removed := []string{}
	for _, found := range copies {
		if err := slot.RemoveAttachedCopy(ctx, found.File); err != nil {
			return removed, fmt.Errorf("remove %s: %w", found.File, err)
		}
		removed = append(removed, fmt.Sprintf("removed %s from the checkout, unchanged since it was attached as %s", found.File, found.Name))
	}
	return removed, nil
}

// UncommittedChanges describes what releasing a checkout would find.
type UncommittedChanges struct {
	Files    []string `json:"files"`
	Attached []string `json:"attached"`
}

func (a *App) ItemUncommittedChanges(ctx context.Context, opts ResolveOptions) (UncommittedChanges, error) {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil {
		return UncommittedChanges{Files: []string{}, Attached: []string{}}, err
	}
	return a.uncommittedChanges(ctx, m)
}
func (a *App) uncommittedChanges(ctx context.Context, m model.Manifest) (UncommittedChanges, error) {
	result := UncommittedChanges{Files: []string{}, Attached: []string{}}
	if !m.Checkout.Present() || m.Checkout.Claim == nil || a.Git == nil {
		return result, nil
	}
	slot, err := a.workspaceSlots().Slot(ctx, m)
	if err != nil {
		return result, err
	}
	status, err := workspacecore.GitOperations(slot).StatusPorcelain(ctx)
	if err != nil {
		return result, fmt.Errorf("could not inspect checkout status: %w", err)
	}
	for _, line := range strings.Split(status, "\n") {
		if len(line) > 3 && !strings.HasPrefix(line, "??") {
			result.Files = append(result.Files, line[3:])
		}
	}
	copies, rest, err := a.attachedCopies(ctx, m)
	if err != nil {
		return result, err
	}
	result.Files = append(result.Files, rest...)
	for _, found := range copies {
		result.Attached = append(result.Attached, found.File)
	}
	return result, nil
}
