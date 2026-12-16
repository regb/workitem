package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// rpcAccess lists, grants and revokes access to items, branches and profiles.
func rpcAccess(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	action := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	fs := newFlagSet("access "+action, cfg.Stderr)
	switch action {
	case "list":
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		value, err := cfg.API.Items.ListAccess(ctx, rpcRequest(cfg, &v1.ListAccessRequest{}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		fmt.Fprintln(cfg.Stdout, "An item's agent has write on its own item, manage on its delegations, and message on its owner.")
		if len(value.Msg.Entries) == 0 {
			fmt.Fprintln(cfg.Stdout, "No explicit access entries.")
		}
		for _, e := range value.Msg.Entries {
			fmt.Fprintf(cfg.Stdout, "%s\t%s on %s\t%s\t%s\n", e.Id, subjectText(e.Subject), onText(e.Target), levelName(e.Level), untilText(e.ExpiresAt))
		}
		return nil
	case "grant":
		item := fs.String("item", "", "the item whose agent is granted")
		every := fs.Bool("every-item", false, "grant every item's agent")
		on := fs.String("on", "", "the item granted on")
		everything := fs.Bool("everything", false, "grant on every item")
		branch := fs.String("on-branch", "", "the branch granted on; requires --repo")
		repo := fs.String("repo", "", "the branch's repository, or the repository --everything is limited to")
		profile := fs.String("on-profile", "", "the agent profile granted on")
		placement := fs.String("on-placement-profile", "", "the placement profile granted on")
		onRepo := fs.String("on-repo", "", "the repository granted on")
		environment := fs.String("on-env", "", "the repository environment granted on: write gives it to items")
		level := fs.String("level", "", "view, message, write, control or manage")
		forDuration := fs.String("for", "", "end the grant after this long, such as 30m, 1h or 2d; without --for or --until it lasts until revoked")
		until := fs.String("until", "", "end the grant at this time: RFC 3339, or YYYY-MM-DD HH:MM local time")
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		targets := 0
		for _, selected := range []bool{*on != "", *branch != "", *profile != "", *placement != "", *onRepo != "", *environment != "", *everything} {
			if selected {
				targets++
			}
		}
		if (*item == "") == !*every || targets != 1 || *branch != "" && *repo == "" || *repo != "" && *branch == "" && *environment == "" && !*everything || *level == "" || fs.NArg() != 0 {
			return usageErr{errors.New("usage: wi access grant (--item ITEM | --every-item) (--on ITEM | --on-repo REPO | --on-branch BRANCH --repo REPO | --on-profile NAME | --on-placement-profile NAME | --on-env NAME [--repo REPO] | --everything [--repo REPO]) --level view|message|write|control|manage [--for DURATION | --until TIME]")}
		}
		if *forDuration != "" && *until != "" {
			return usageErr{errors.New("give --for or --until, not both")}
		}
		expiresAt, err := grantExpiry(*forDuration, *until, time.Now())
		if err != nil {
			return usageErr{err}
		}
		parsed, err := model.ParseAccessLevel(*level)
		if err != nil {
			return usageErr{err}
		}
		request := &v1.GrantAccessRequest{Subject: model.EveryItemPrincipal, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM}, Level: v1.AccessLevel(parsed)}
		if expiresAt != nil {
			request.ExpiresAt = timestamppb.New(*expiresAt)
		}
		if *item != "" {
			id, err := rpcSelect(ctx, cfg, *item)
			if err != nil {
				return err
			}
			request.Subject = model.ItemPrincipal(id)
		}
		if *on != "" {
			id, err := rpcSelect(ctx, cfg, *on)
			if err != nil {
				return err
			}
			request.Target = &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: id}
		}
		if *everything && *repo != "" {
			repositoryID, err := rpcRepository(ctx, cfg, *repo)
			if err != nil {
				return err
			}
			request.Target = &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM, RepositoryId: repositoryID}
		}
		if *branch != "" {
			repositoryID, err := rpcRepository(ctx, cfg, *repo)
			if err != nil {
				return err
			}
			request.Target = &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_BRANCH, Id: *branch, RepositoryId: repositoryID}
		}
		if *profile != "" {
			request.Target = &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PROFILE, Id: *profile}
		}
		if *placement != "" {
			request.Target = &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE, Id: *placement}
		}
		if *environment != "" {
			repositoryID, err := rpcRepository(ctx, cfg, *repo)
			if err != nil {
				return err
			}
			request.Target = &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ENVIRONMENT, Id: *environment, RepositoryId: repositoryID}
		}
		if *onRepo != "" {
			repositoryID, err := rpcRepository(ctx, cfg, *onRepo)
			if err != nil {
				return err
			}
			request.Target = &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_REPOSITORY, Id: repositoryID}
		}
		value, err := cfg.API.Items.GrantAccess(ctx, rpcRequest(cfg, request))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		fmt.Fprintf(cfg.Stdout, "%s may %s %s, %s\n", subjectText(value.Msg.Entry.Subject), levelName(value.Msg.Entry.Level), onText(value.Msg.Entry.Target), untilText(value.Msg.Entry.ExpiresAt))
		return nil
	case "revoke":
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return usageErr{errors.New("usage: wi access revoke ENTRY-ID")}
		}
		value, err := cfg.API.Items.RevokeAccess(ctx, rpcRequest(cfg, &v1.RevokeAccessRequest{EntryId: fs.Arg(0)}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		fmt.Fprintln(cfg.Stdout, "revoked", fs.Arg(0))
		return nil
	case "requests":
		item := fs.String("item", "", "only this item's agent's requests")
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usageErr{errors.New("usage: wi access requests [--item ITEM]")}
		}
		request := &v1.ListAccessRequestsRequest{}
		if *item != "" {
			id, err := rpcSelect(ctx, cfg, *item)
			if err != nil {
				return err
			}
			request.Subject = model.ItemPrincipal(id)
		}
		value, err := cfg.API.Items.ListAccessRequests(ctx, rpcRequest(cfg, request))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		if len(value.Msg.Requests) == 0 {
			fmt.Fprintln(cfg.Stdout, "No access requests.")
		}
		for _, r := range value.Msg.Requests {
			fmt.Fprintf(cfg.Stdout, "%s asks %s on item %s (has %s, refused %d times, last %s)\n", subjectText(r.Subject), levelName(r.Needed), r.ItemId, levelName(r.Has), r.Refusals, humanTime(r.LastRefusedAt))
		}
		return nil
	case "dismiss":
		item := fs.String("item", "", "the item whose agent asked")
		on := fs.String("on", "", "the item it asked for")
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		if *item == "" || *on == "" || fs.NArg() != 0 {
			return usageErr{errors.New("usage: wi access dismiss --item ITEM --on ITEM")}
		}
		subject, err := rpcSelect(ctx, cfg, *item)
		if err != nil {
			return err
		}
		target, err := rpcSelect(ctx, cfg, *on)
		if err != nil {
			return err
		}
		value, err := cfg.API.Items.DismissAccessRequest(ctx, rpcRequest(cfg, &v1.DismissAccessRequestRequest{Subject: model.ItemPrincipal(subject), ItemId: target}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		fmt.Fprintf(cfg.Stdout, "dismissed the request of %s on item %s\n", subjectText(model.ItemPrincipal(subject)), target)
		return nil
	}
	return usageErr{fmt.Errorf("unknown access action %q", action)}
}

func subjectText(subject string) string {
	if subject == model.EveryItemPrincipal {
		return "every item's agent"
	}
	return subject + "'s agent"
}

func onText(target *v1.AccessTarget) string {
	if target == nil {
		return "unknown target"
	}
	switch target.Kind {
	case v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM:
		return "item " + target.Id
	case v1.AccessTargetKind_ACCESS_TARGET_KIND_BRANCH:
		return "branch " + target.Id + " in repository " + target.RepositoryId
	case v1.AccessTargetKind_ACCESS_TARGET_KIND_PROFILE:
		return "profile " + target.Id
	case v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE:
		return "placement profile " + target.Id
	case v1.AccessTargetKind_ACCESS_TARGET_KIND_REPOSITORY:
		return "repository " + target.Id
	case v1.AccessTargetKind_ACCESS_TARGET_KIND_ENVIRONMENT:
		return "environment " + target.Id + " in repository " + target.RepositoryId
	case v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM:
		if target.RepositoryId != "" {
			return "every item in repository " + target.RepositoryId
		}
		return "every item"
	default:
		return "unknown target"
	}
}

func levelName(level v1.AccessLevel) string {
	return model.AccessLevel(level).String()
}

// grantExpiry reads --for or --until: nil when neither is given, a grant
// that lasts until revoked.
func grantExpiry(forDuration, until string, now time.Time) (*time.Time, error) {
	switch {
	case forDuration != "":
		d, err := parseGrantDuration(forDuration)
		if err != nil {
			return nil, err
		}
		at := now.Add(d)
		return &at, nil
	case until != "":
		at, err := time.Parse(time.RFC3339, until)
		if err != nil {
			at, err = time.ParseInLocation("2006-01-02 15:04", until, time.Local)
		}
		if err != nil {
			return nil, fmt.Errorf("--until %q: use RFC 3339 (2026-12-11T21:00:00+01:00) or YYYY-MM-DD HH:MM local time", until)
		}
		if !at.After(now) {
			return nil, fmt.Errorf("--until %s has passed", until)
		}
		return &at, nil
	}
	return nil, nil
}

// parseGrantDuration reads a Go duration, or a whole number of days ("2d").
func parseGrantDuration(text string) (time.Duration, error) {
	d, err := time.ParseDuration(text)
	if days, found := strings.CutSuffix(text, "d"); err != nil && found {
		if n, convErr := strconv.Atoi(days); convErr == nil && n > 0 {
			d, err = time.Duration(n)*24*time.Hour, nil
		}
	}
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("--for %q: use a positive duration such as 30m, 1h or 2d", text)
	}
	return d, nil
}

// untilText says when an entry ends.
func untilText(expiresAt *timestamppb.Timestamp) string {
	if expiresAt == nil {
		return "until revoked"
	}
	return "until " + expiresAt.AsTime().Local().Format("2006-01-02 15:04:05 MST")
}
