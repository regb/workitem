package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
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
			fmt.Fprintf(cfg.Stdout, "%s\t%s on %s\t%s\n", e.Id, subjectText(e.Subject), onText(e.Target), levelName(e.Level))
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
		level := fs.String("level", "", "view, message, write, control or manage")
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		targets := 0
		for _, selected := range []bool{*on != "", *branch != "", *profile != "", *placement != "", *onRepo != "", *everything} {
			if selected {
				targets++
			}
		}
		if (*item == "") == !*every || targets != 1 || *branch != "" && *repo == "" || *repo != "" && *branch == "" && !*everything || *level == "" || fs.NArg() != 0 {
			return usageErr{errors.New("usage: wi access grant (--item ITEM | --every-item) (--on ITEM | --on-repo REPO | --on-branch BRANCH --repo REPO | --on-profile NAME | --on-placement-profile NAME | --everything [--repo REPO]) --level view|message|write|control|manage")}
		}
		parsed, err := model.ParseAccessLevel(*level)
		if err != nil {
			return usageErr{err}
		}
		request := &v1.GrantAccessRequest{Subject: model.EveryItemPrincipal, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM}, Level: v1.AccessLevel(parsed)}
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
		fmt.Fprintf(cfg.Stdout, "%s may %s %s\n", subjectText(value.Msg.Entry.Subject), levelName(value.Msg.Entry.Level), onText(value.Msg.Entry.Target))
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
