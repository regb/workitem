package cli

import (
	"context"
	"errors"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func rpcPlacementDefault(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("placement default", cfg.Stderr)
	repo := fs.String("repo", "", "registered repository")
	installation := fs.Bool("installation", false, "the default of every repository without its own")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 1 || *installation && *repo != "" {
		return usageErr{errors.New("usage: wi placement default [PROFILE] --repo NAME|--installation")}
	}
	if *installation {
		listed, err := cfg.API.Placements.ListPlacementProfiles(ctx, rpcRequest(cfg, &v1.ListPlacementProfilesRequest{}))
		if err != nil {
			return err
		}
		if fs.NArg() == 0 {
			return rpcEmit(cfg, jsonOut, &v1.SetDefaultPlacementResponse{Profile: listed.Msg.DefaultProfile, Revision: listed.Msg.Revision})
		}
		value, err := cfg.API.Placements.SetDefaultPlacement(ctx, rpcRequest(cfg, &v1.SetDefaultPlacementRequest{Profile: fs.Arg(0), ExpectedRevision: &listed.Msg.Revision}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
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
