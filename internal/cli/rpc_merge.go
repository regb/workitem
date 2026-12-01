package cli

import (
	"context"
	"errors"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

func rpcMerge(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("merge", cfg.Stderr)
	selected := fs.String("item", "", "source item")
	target := fs.String("target", "", "target branch")
	local := fs.Bool("local", false, "skip upstream synchronization")
	rebase := fs.Bool("rebase", false, "preserve rebased commit series")
	requestMerge := fs.Bool("request", false, "request a merge of the current checkout")
	withdraw := fs.Bool("withdraw", false, "withdraw your outstanding merge request")
	revision := fs.String("revision", "", "merge exactly this captured revision")
	message := fs.String("message", "", "squash message, defaults to item title")
	approved := fs.Bool("approved", false, "merge only an approved revision")
	var reviewers repeatFlag
	fs.Var(&reviewers, "by", "reviewer whose approval is required; repeatable")
	fs.StringVar(message, "m", "", "squash message")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return errors.New("merge takes at most one item; pass the target with --target")
	}
	if *rebase && *message != "" {
		return errors.New("--message is only used by squash merge")
	}
	if *requestMerge && *withdraw {
		return errors.New("--request and --withdraw are mutually exclusive")
	}
	if *requestMerge && (*revision != "" || *local) {
		return errors.New("--request cannot be combined with --revision or --local")
	}
	if (*requestMerge || *withdraw) && (*approved || len(reviewers) > 0) {
		return errors.New("--approved and --by apply to a merge, not to a request")
	}
	if *withdraw && (*target != "" || *message != "" || *rebase || *revision != "" || *local) {
		return errors.New("--withdraw cannot be combined with merge options")
	}
	selector := *selected
	if fs.NArg() == 1 {
		if selector != "" {
			return errors.New("pass the item as an argument or with --item, not both")
		}
		selector = fs.Arg(0)
	}
	id, err := rpcSelect(ctx, cfg, selector)
	if err != nil {
		return err
	}
	if *requestMerge || *withdraw {
		kind := v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW
		if *withdraw {
			kind = v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_REQUEST
		}
		operation, err := model.NewID()
		if err != nil {
			return err
		}
		value, err := cfg.API.Reviews.SetReviewIntent(ctx, rpcRequest(cfg, &v1.SetReviewIntentRequest{ItemId: id, OperationId: operation, Kind: kind, TargetBranch: *target, Message: *message, Rebase: *rebase}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	request := &v1.IntegrateItemRequest{ItemId: id, TargetBranch: *target, Local: *local, Rebase: *rebase, Message: *message, RevisionId: *revision, RequireApproval: *approved || len(reviewers) > 0}
	for _, reviewer := range reviewers {
		principal, err := rpcPrincipal(ctx, cfg, reviewer)
		if err != nil {
			return err
		}
		request.ApprovedBy = append(request.ApprovedBy, principal)
	}
	// An agent merging its own item does so from inside its turn; its
	// credential tells the daemon, and the merge does not wait for that turn.
	value, err := cfg.API.Repositories.IntegrateItem(ctx, rpcRequest(cfg, request))
	if err != nil {
		return err
	}
	value.Msg.Job, err = rpcWaitJob(ctx, cfg, value.Msg.Job, jsonOut)
	if err != nil {
		return err
	}
	return rpcEmit(cfg, jsonOut, value.Msg)
}

// rpcPrincipal is the principal a reviewer argument names: user:NAME or
// item:ID as given, otherwise an item selector.
func rpcPrincipal(ctx context.Context, cfg Config, value string) (string, error) {
	if strings.HasPrefix(value, "user:") || strings.HasPrefix(value, "item:") {
		return value, nil
	}
	id, err := rpcSelect(ctx, cfg, value)
	if err != nil {
		return "", err
	}
	return model.ItemPrincipal(id), nil
}
