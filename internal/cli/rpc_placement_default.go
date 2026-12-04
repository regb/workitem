package cli

import (
	"context"
	"errors"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func rpcPlacementDefault(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("placement default", cfg.Stderr)
	repo := fs.String("repo", "", "registered repository")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return usageErr{errors.New("usage: wi placement default [PROFILE] --repo NAME")}
	}
	repository, err := rpcRepository(ctx, cfg, *repo)
	if err != nil {
		return err
	}
	current, err := cfg.API.Placements.GetRepositoryPlacement(ctx, rpcRequest(cfg, &v1.GetRepositoryPlacementRequest{RepositoryId: repository}))
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return rpcEmit(cfg, jsonOut, current.Msg)
	}
	value, err := cfg.API.Placements.SetRepositoryPlacement(ctx, rpcRequest(cfg, &v1.SetRepositoryPlacementRequest{RepositoryId: repository, Profile: fs.Arg(0), ExpectedRevision: &current.Msg.Revision}))
	if err != nil {
		return err
	}
	return rpcEmit(cfg, jsonOut, value.Msg)
}
