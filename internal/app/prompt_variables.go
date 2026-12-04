package app

import (
	"context"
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
	if (wants("revision") || wants("revision_commit") || wants("revision_base")) && a.ReviewRecords != nil {
		facts, err := a.PromptRevisionFacts(ctx, m.ID, prefix, "")
		if err != nil {
			return nil, err
		}
		for key, value := range facts {
			values[key] = value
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

// PromptRevisionFacts selects one recorded revision, without observing Git.
func (a *App) PromptRevisionFacts(ctx context.Context, itemID, prefix, selected string) (map[string]string, error) {
	values := map[string]string{}
	if a.ReviewRecords == nil {
		return values, nil
	}
	state, err := a.ReviewRecords.LoadReview(ctx, itemID)
	if err != nil {
		return nil, err
	}
	revision := selected
	if revision == "" {
		if request := state.OutstandingRequest(); request != nil {
			revision = request.Revision
		} else if len(state.Revisions) > 0 {
			revision = state.Revisions[len(state.Revisions)-1].ID
		}
	}
	if revision == "" {
		return values, nil
	}
	captured, err := state.Find(revision)
	if err != nil {
		return nil, err
	}
	values[prefix+".revision"] = captured.ID
	values[prefix+".revision_commit"] = captured.Commit
	values[prefix+".revision_base"] = captured.Base
	return values, nil
}
