package app

import (
	"context"
	"errors"
)

// PromptItemVariables returns the available facts about an item. Optional
// facts, such as a captured revision or an unmaterialized branch, are omitted;
// the template renderer refuses a placeholder for an unavailable fact.
func (a *App) PromptItemVariables(ctx context.Context, itemID, prefix string, requested []string) (map[string]string, error) {
	m, err := a.ResolveItem(ctx, resolvePromptItem(itemID))
	if err != nil {
		return nil, err
	}
	slug := m.Slug
	if slug == "" {
		slug = m.ClosedSlug
	}
	values := map[string]string{
		prefix + ".id":           m.ID,
		prefix + ".slug":         slug,
		prefix + ".title":        m.Title,
		prefix + ".branch":       m.Checkout.Specification.Branch,
		prefix + ".created_from": m.Repository.CreatedFromCommit,
	}
	wants := func(key string) bool {
		if requested == nil {
			return true
		}
		for _, name := range requested {
			if name == prefix+"."+key {
				return true
			}
		}
		return false
	}
	if wants("revision") && a.ReviewRecords != nil {
		state, err := a.ReviewRecords.LoadReview(ctx, m.ID)
		if err != nil {
			return nil, err
		}
		if request := state.OutstandingRequest(); request != nil {
			values[prefix+".revision"] = request.Revision
		} else if len(state.Revisions) > 0 {
			values[prefix+".revision"] = state.Revisions[len(state.Revisions)-1].ID
		}
	}
	if !wants("head") && !wants("upstream_head") && !wants("merge_base") {
		return values, nil
	}
	g, err := a.reviewGit()
	if err != nil {
		return values, nil
	}
	dir := m.Repository.OperationalRoot()
	head := m.Repository.CreatedFromCommit
	if m.Checkout.Specification.Branch != "" {
		if exists, err := a.Git.BranchExists(ctx, dir, m.Checkout.Specification.Branch); err != nil {
			return nil, err
		} else if exists {
			head, err = g.ReviewResolve(ctx, dir, "refs/heads/"+m.Checkout.Specification.Branch)
			if err != nil {
				return nil, err
			}
		}
	}
	if head != "" {
		values[prefix+".head"] = head
	}
	if !wants("upstream_head") && !wants("merge_base") {
		return values, nil
	}
	upstream, err := a.ItemUpstreamBase(ctx, m)
	if err != nil {
		return nil, err
	}
	upstreamHead, err := g.ReviewResolve(ctx, dir, upstream)
	if err != nil {
		return nil, err
	}
	values[prefix+".upstream_head"] = upstreamHead
	if head != "" {
		base, err := g.ReviewMergeBase(ctx, dir, head, upstreamHead)
		if err != nil {
			return nil, err
		}
		values[prefix+".merge_base"] = base
	}
	return values, nil
}

func resolvePromptItem(id string) ResolveOptions { return ResolveOptions{Selector: id} }

// PromptItemBase selects an immutable review snapshot when one exists, or
// the branch head otherwise. It returns the selected revision ID alongside
// its commit, empty for a head fallback. It does not modify a workspace.
func (a *App) PromptItemBase(ctx context.Context, itemID string) (string, string, error) {
	m, err := a.ResolveItem(ctx, resolvePromptItem(itemID))
	if err != nil {
		return "", "", err
	}
	if a.ReviewRecords != nil {
		state, err := a.ReviewRecords.LoadReview(ctx, m.ID)
		if err != nil {
			return "", "", err
		}
		revision := ""
		if request := state.OutstandingRequest(); request != nil {
			revision = request.Revision
		} else if len(state.Revisions) > 0 {
			revision = state.Revisions[len(state.Revisions)-1].ID
		}
		if revision != "" {
			captured, err := state.Find(revision)
			if err != nil {
				return "", "", err
			}
			return captured.Commit, revision, nil
		}
	}
	values, err := a.PromptItemVariables(ctx, itemID, "target", []string{"target.head"})
	if err != nil {
		return "", "", err
	}
	if head := values["target.head"]; head != "" {
		return head, "", nil
	}
	return "", "", errors.New("target item has no starting commit or branch head")
}
