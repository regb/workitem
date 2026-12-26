package cli

import (
	"context"
	"errors"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func rpcMove(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("move", cfg.Stderr)
	selected := fs.String("item", "", "item")
	place := fs.String("place", "", "placement profile")
	force := fs.Bool("force", false, "abort a busy agent, leave an unreachable slot")
	confirmed := fs.Bool("confirm-attached-terminal", false, "confirm disconnecting terminal clients")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	if *place == "" {
		return usageErr{errors.New("wi move requires --place PROFILE")}
	}
	selector, err := itemSelectorFromFlag(fs, *selected)
	if err != nil {
		return usageErr{err}
	}
	id, err := rpcSelect(ctx, cfg, selector)
	if err != nil {
		return err
	}
	value, err := cfg.API.Lifecycle.MoveItem(ctx, rpcRequest(cfg, &v1.MoveItemRequest{ItemId: id, PlacementProfile: *place, Force: *force, ConfirmAttachedTerminal: *confirmed}))
	if err != nil {
		return err
	}
	value.Msg.Job, err = rpcWaitJob(ctx, cfg, value.Msg.Job, jsonOut)
	if err != nil {
		return err
	}
	value.Msg.Item, err = rpcCurrentItem(ctx, cfg, id)
	if err != nil {
		return err
	}
	return rpcEmit(cfg, jsonOut, value.Msg)
}
