package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/types/known/structpb"
)

func rpcPlacement(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	if len(args) == 0 {
		return usageErr{errors.New("usage: wi placement profile list|add|put|remove, or wi placement drivers")}
	}
	if args[0] == "doctor" || args[0] == "collect" {
		return rpcPlacementMaintenance(ctx, args, cfg, jsonOut)
	}
	if args[0] == "default" {
		return rpcPlacementDefault(ctx, args[1:], cfg, jsonOut)
	}
	if args[0] == "drivers" {
		if len(args) != 1 {
			return usageErr{errors.New("usage: wi placement drivers")}
		}
		value, err := cfg.API.Placements.ListSlotDrivers(ctx, rpcRequest(cfg, &v1.ListSlotDriversRequest{}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	if args[0] != "profile" {
		return usageErr{fmt.Errorf("unknown placement command %q", args[0])}
	}
	args = args[1:]
	action := "list"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	switch action {
	case "list":
		if len(args) != 0 {
			return usageErr{errors.New("usage: wi placement profile list")}
		}
		value, err := cfg.API.Placements.ListPlacementProfiles(ctx, rpcRequest(cfg, &v1.ListPlacementProfilesRequest{}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "add", "put", "remove":
	default:
		return usageErr{fmt.Errorf("unknown placement profile action %q", action)}
	}
	fs := newFlagSet("placement profile "+action, cfg.Stderr)
	var driver, label, checkout, isolation string
	var settings, passEnvironment repeatFlag
	var poolLimit, warmLimit uint
	var orphanTimeout time.Duration
	if action != "remove" {
		fs.UintVar(&poolLimit, "pool-limit", 0, "most slots the profile keeps at once; 0 for no limit")
		fs.UintVar(&warmLimit, "warm-limit", 0, "most released slots the profile keeps warm per repository; 0 for none (default 4)")
		fs.DurationVar(&orphanTimeout, "orphan-timeout", 0, "how long an agent in a slot out of reach works on before the slot stops it, such as 12h (default 24h)")
		fs.StringVar(&driver, "driver", "host", "slot driver")
		fs.StringVar(&label, "label", "", "label")
		fs.StringVar(&checkout, "checkout-mode", "", "checkout mode")
		fs.StringVar(&isolation, "isolation", "", "isolation policy")
		fs.Var(&passEnvironment, "pass-environment", "environment variable name; repeatable")
		fs.Var(&settings, "set", "driver config KEY=VALUE; repeatable")
	}
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 || (action == "remove" && fs.NArg() != 1) {
		return usageErr{errors.New("placement profile action requires a name")}
	}
	name := fs.Arg(0)
	values := map[string]any{}
	settings = append(settings, fs.Args()[1:]...)
	for _, entry := range settings {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(key) == "" {
			return usageErr{errors.New("placement profile settings use KEY=VALUE")}
		}
		var parsed any
		if json.Unmarshal([]byte(value), &parsed) != nil {
			parsed = value
		}
		values[key] = parsed
	}
	current, err := cfg.API.Placements.ListPlacementProfiles(ctx, rpcRequest(cfg, &v1.ListPlacementProfilesRequest{}))
	if err != nil {
		return err
	}
	if action == "remove" {
		value, err := cfg.API.Placements.DeletePlacementProfile(ctx, rpcRequest(cfg, &v1.DeletePlacementProfileRequest{Name: name, ExpectedRevision: &current.Msg.Revision}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	// The profile's environment is changed with wi env --place, and kept
	// when the profile is put again.
	env, secretNames := map[string]string{}, map[string]string{}
	for _, profile := range current.Msg.Profiles {
		if profile.Name != name {
			continue
		}
		if action == "add" {
			return usageErr{fmt.Errorf("placement profile %q already exists; use put to replace it", name)}
		}
		env, secretNames = profile.Environment, profile.EnvironmentSecrets
	}
	config, err := structpb.NewStruct(values)
	if err != nil {
		return err
	}
	profile := &v1.PlacementProfile{Name: name, Driver: driver, Label: label, Config: config, PassEnvironment: passEnvironment, Environment: env, EnvironmentSecrets: secretNames, CheckoutMode: checkout, Isolation: isolation, PoolLimit: uint32(min(poolLimit, 1<<31))}
	if visitedFlags(fs)["warm-limit"] {
		limit := uint32(min(warmLimit, 1<<31))
		profile.WarmLimit = &limit
	}
	if visitedFlags(fs)["orphan-timeout"] {
		if orphanTimeout < time.Second || orphanTimeout > model.MaxOrphanTimeout {
			return usageErr{fmt.Errorf("--orphan-timeout must be between 1s and %s", model.MaxOrphanTimeout)}
		}
		seconds := uint32(orphanTimeout / time.Second)
		profile.OrphanTimeoutSeconds = &seconds
	}
	value, err := cfg.API.Placements.PutPlacementProfile(ctx, rpcRequest(cfg, &v1.PutPlacementProfileRequest{Profile: profile, ExpectedRevision: &current.Msg.Revision}))
	if err != nil {
		return err
	}
	return rpcEmit(cfg, jsonOut, value.Msg)
}
