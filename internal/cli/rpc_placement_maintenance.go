package cli

import (
	"context"
	"errors"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func rpcPlacementMaintenance(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	if args[0] == "collect" {
		fs := newFlagSet("placement collect", cfg.Stderr)
		profile := fs.String("profile", "", "destroy this placement profile's warm slots instead of orphans")
		repo := fs.String("repo", "", "with --profile, only the warm slots of this repository")
		if err := rpcParse(fs, args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return usageErr{errors.New("usage: wi placement collect [--profile NAME [--repo REPO]]")}
		}
		if *repo != "" && *profile == "" {
			return usageErr{errors.New("--repo requires --profile")}
		}
		request := &v1.CollectSlotsRequest{Profile: *profile}
		if *repo != "" {
			id, err := rpcRepository(ctx, cfg, *repo)
			if err != nil {
				return err
			}
			request.RepositoryId = id
		}
		value, err := cfg.API.Placements.CollectSlots(ctx, rpcRequest(cfg, request))
		if err != nil {
			return err
		}
		value.Msg.Job, err = rpcWaitJob(ctx, cfg, value.Msg.Job, jsonOut)
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	fs := newFlagSet("placement doctor", cfg.Stderr)
	var commands repeatFlag
	fs.Var(&commands, "command", "additional command required on PATH; repeatable")
	if err := rpcParse(fs, args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageErr{errors.New("usage: wi placement doctor PROFILE [--command NAME]")}
	}
	value, err := cfg.API.Placements.CheckPlacementProfile(ctx, rpcRequest(cfg, &v1.CheckPlacementProfileRequest{Profile: fs.Arg(0), Commands: commands}))
	if err != nil {
		return err
	}
	value.Msg.Job, err = rpcWaitJob(ctx, cfg, value.Msg.Job, jsonOut)
	if err != nil {
		return err
	}
	if err := rpcEmit(cfg, jsonOut, value.Msg); err != nil {
		return err
	}
	if result := value.Msg.Job.GetPlacementCheck(); result != nil && !result.Ok {
		return errors.New("placement checks failed")
	}
	return nil
}
