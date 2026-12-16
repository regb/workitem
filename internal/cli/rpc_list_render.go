package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apiview"
	"github.com/regb/workitem/internal/app"
	view "github.com/regb/workitem/internal/app/view"
	"github.com/regb/workitem/internal/config"
)

func rpcRenderList(ctx context.Context, cfg Config, value *v1.ListItemsResponse, mode string, ids, noAgent, grouped bool) error {
	result, agents, ordered := rpcWorkList(cfg, value, mode, noAgent, grouped)
	current := ""
	if selected, e := rpcSelect(ctx, cfg, ""); e == nil {
		current = selected
	}
	for _, warning := range value.Warnings {
		fmt.Fprintln(cfg.Stderr, "warning:", warning)
	}
	printWorkList(cfg.Stdout, result, mode, colorEnabled(cfg.Env, cfg.Stdout), agents, listDisplayOptions{ShowIDs: ids || mode != "active", CurrentID: current, Ordered: ordered})
	if value.NextPageToken != "" {
		fmt.Fprintf(cfg.Stderr, "More items: repeat this query with --page-token %s\n", value.NextPageToken)
	}
	return nil
}

// rpcWorkList turns an API list into the work-list presentation model. When
// grouping is disabled it also supplies the rows in the API's order.
func rpcWorkList(cfg Config, value *v1.ListItemsResponse, mode string, noAgent, grouped bool) (app.WorkListResult, map[string]string, []app.WorkListItem) {
	result := app.WorkListResult{}
	result.DeepWork.Limit = config.Default().DeepWork.MaxActive
	if cfg.GlobalConfig != nil {
		result.DeepWork.Limit = cfg.GlobalConfig.DeepWork.MaxActive
	}
	result.DeepWork.Active = int(value.DeepWorkActive)
	agents := map[string]string{}
	var ordered []app.WorkListItem
	if !grouped {
		ordered = make([]app.WorkListItem, 0, len(value.Items))
	}
	for i, row := range value.Items {
		blockers := apiview.Blockers(row.Blockers)
		waiting := false
		for _, blocker := range blockers {
			if blocker.Open(time.Now()) {
				waiting = true
			}
		}
		item := app.WorkListItem{Section: strings.ToLower(strings.TrimPrefix(row.Section.String(), "LIST_SECTION_")), ID: row.Id, Slug: row.Slug, Title: row.Title, State: apiview.State(row.State), Resolution: apiview.Resolution(row.Resolution), DeepWork: row.DeepWork, Labels: row.Labels, RepositoryID: row.RepositoryId, Repository: row.RepositoryName, Blockers: blockers, Waiting: waiting, UpdatedAt: apiview.Time(row.UpdatedAt)}
		if item.Repository == "" {
			item.Repository = row.RepositoryId
		}
		item.CapacityFull = item.DeepWork && item.State == "backlog" && result.DeepWork.Active >= result.DeepWork.Limit
		if o := row.Observation; o != nil {
			item.Unread = o.Unread
			item.ReadyToMerge = o.ReadyToMerge
			item.Review = reviewMarker(o.Review)
			for _, action := range o.Actions {
				item.Actions = append(item.Actions, apiview.ActionKind(action.Kind))
			}
			if o.NeedsAttention {
				item.AttentionRank = i + 1
			}
			if !noAgent && mode != "archived" && item.State == "active" {
				status := apiview.Status(o.AgentStatus)
				agents[item.ID] = status
				bucket := agentListBucket(status)
				if o.WorktreeStatus == v1.WorktreeStatus_WORKTREE_STATUS_PROBLEM {
					bucket = "needs_fixing"
				}
				item.Agent = &view.AgentStatus{Status: status, Label: status, Bucket: bucket, Reason: o.AgentReason}
				item.Worktree = &view.WorktreeStatus{Status: apiview.Worktree(o.WorktreeStatus), Dirty: o.WorktreeDirty, Reason: o.WorktreeReason, BranchMismatch: o.BranchMismatch}
			}
		}
		if !grouped {
			ordered = append(ordered, item)
			continue
		}
		switch item.State {
		case "closed":
			result.Sections.Closed = append(result.Sections.Closed, item)
		case "backlog":
			result.Sections.Backlog = append(result.Sections.Backlog, item)
		case "active":
			if waiting {
				result.Sections.Waiting = append(result.Sections.Waiting, item)
			} else {
				result.Sections.Active = append(result.Sections.Active, item)
			}
		}
	}
	return result, agents, ordered
}
