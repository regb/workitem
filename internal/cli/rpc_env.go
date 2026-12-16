package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// rpcEnv manages environments: a repository's default (the default), a
// repository's named one (--env NAME), or a placement profile's (--place).
func rpcEnv(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	action := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	fs := newFlagSet("env "+action, cfg.Stderr)
	selected := fs.String("repo", "", "repository")
	name := fs.String("env", "", "a named environment of the repository")
	place := fs.String("place", "", "a placement profile's environment")
	showValues := fs.Bool("show-values", false, "show values")
	secret := fs.String("secret", "", "with set, the stored secret KEY refers to")
	description := fs.String("description", "", "with create or edit, what the environment is for")
	isolation := fs.String("isolation", "", "with create or edit, the least isolation an item's placement needs: none, process, container or vm")
	var hosts repeatFlag
	fs.Var(&hosts, "host", "with create or edit, a host the environment's access is for; repeatable")
	noHosts := fs.Bool("no-hosts", false, "with edit, remove the environment's hosts")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if *place != "" && (*name != "" || *selected != "") {
		return usageErr{errors.New("--place names a placement profile's environment, without --repo or --env")}
	}
	if *secret != "" && (action != "set" || fs.NArg() != 1 || strings.Contains(fs.Arg(0), "=")) {
		return usageErr{errors.New("--secret goes with set and one KEY: wi env set KEY --secret NAME")}
	}
	switch action {
	case "create", "edit", "remove":
		if *place != "" || *name != "" || fs.NArg() != 1 {
			return usageErr{fmt.Errorf("usage: wi env %s NAME [--repo REPO]", action)}
		}
	}
	if action == "list" && *name != "" {
		action = "show"
	}
	if *place != "" {
		return rpcPlacementEnv(ctx, cfg, jsonOut, action, *place, fs.Args(), *secret, *showValues)
	}
	repo, err := rpcRepository(ctx, cfg, *selected)
	if err != nil {
		return err
	}
	switch action {
	case "list":
		if fs.NArg() != 0 {
			return usageErr{errors.New("usage: wi env list [--repo REPO]")}
		}
		value, err := cfg.API.Repositories.ListEnvironments(ctx, rpcRequest(cfg, &v1.ListEnvironmentsRequest{RepositoryId: repo}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "create", "edit":
		r := &v1.PutEnvironmentRequest{RepositoryId: repo, Name: fs.Arg(0), Create: action == "create"}
		if set["description"] {
			r.Description = description
		}
		if set["isolation"] {
			r.MinIsolation = isolation
		}
		if len(hosts) > 0 || *noHosts {
			r.ReplaceHosts, r.Hosts = true, hosts
		}
		if action == "edit" {
			current, err := rpcFindEnvironment(ctx, cfg, repo, fs.Arg(0))
			if err != nil {
				return err
			}
			r.ExpectedRevision = current.Revision
		}
		value, err := cfg.API.Repositories.PutEnvironment(ctx, rpcRequest(cfg, r))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "remove":
		value, err := cfg.API.Repositories.DeleteEnvironment(ctx, rpcRequest(cfg, &v1.DeleteEnvironmentRequest{RepositoryId: repo, Name: fs.Arg(0)}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "show", "set", "unset":
	default:
		return usageErr{fmt.Errorf("unknown env action %q", action)}
	}
	current, err := cfg.API.Repositories.GetEnvironment(ctx, rpcRequest(cfg, &v1.GetEnvironmentRequest{RepositoryId: repo, Environment: *name}))
	if err != nil {
		return err
	}
	if action == "show" {
		redactValues(current.Msg.Variables, *showValues)
		return rpcEmit(cfg, jsonOut, current.Msg)
	}
	r := &v1.UpdateEnvironmentRequest{RepositoryId: repo, Environment: *name, ExpectedRevision: current.Msg.Revision}
	if action == "unset" {
		r.Unset = fs.Args()
	} else if r.Set, err = envVariables(fs.Args(), *secret); err != nil {
		return err
	}
	if len(r.Set) == 0 && len(r.Unset) == 0 {
		return usageErr{fmt.Errorf("usage: wi env %s KEY...", action)}
	}
	value, err := cfg.API.Repositories.UpdateEnvironment(ctx, rpcRequest(cfg, r))
	if err != nil {
		return err
	}
	// What was set is on the command line; the result names the variables
	// without repeating values, which may be sensitive, unless asked to.
	redactValues(value.Msg.Variables, *showValues)
	return rpcEmit(cfg, jsonOut, value.Msg)
}

// redactValues hides the values of variables unless show is set. Secret
// references hold no value, only the secret's name.
func redactValues(variables []*v1.EnvironmentVariable, show bool) {
	if show {
		return
	}
	for _, variable := range variables {
		if variable.Secret == "" {
			variable.Value = "[redacted]"
		}
	}
}

// placementVariables is a placement profile's environment as a repository
// environment reads: values, then secret references, each by key.
func placementVariables(profile *v1.PlacementProfile, revision uint64, show bool) *v1.GetEnvironmentResponse {
	out := &v1.GetEnvironmentResponse{Variables: []*v1.EnvironmentVariable{}, Revision: uint32(revision)}
	for _, key := range slices.Sorted(maps.Keys(profile.Environment)) {
		out.Variables = append(out.Variables, &v1.EnvironmentVariable{Key: key, Value: profile.Environment[key]})
	}
	for _, key := range slices.Sorted(maps.Keys(profile.EnvironmentSecrets)) {
		out.Variables = append(out.Variables, &v1.EnvironmentVariable{Key: key, Secret: profile.EnvironmentSecrets[key]})
	}
	redactValues(out.Variables, show)
	return out
}

// envVariables reads set's arguments: KEY=VALUE..., or one KEY with
// --secret.
func envVariables(args []string, secret string) ([]*v1.EnvironmentVariable, error) {
	if secret != "" {
		return []*v1.EnvironmentVariable{{Key: args[0], Secret: secret}}, nil
	}
	out := []*v1.EnvironmentVariable{}
	for _, arg := range args {
		key, value, ok := strings.Cut(arg, "=")
		if !ok {
			return nil, usageErr{errors.New("variables use KEY=VALUE, or KEY --secret NAME")}
		}
		out = append(out, &v1.EnvironmentVariable{Key: key, Value: value})
	}
	return out, nil
}

func rpcFindEnvironment(ctx context.Context, cfg Config, repo, name string) (*v1.Environment, error) {
	listed, err := cfg.API.Repositories.ListEnvironments(ctx, rpcRequest(cfg, &v1.ListEnvironmentsRequest{RepositoryId: repo}))
	if err != nil {
		return nil, err
	}
	for _, e := range listed.Msg.Environments {
		if e.Name == name {
			return e, nil
		}
	}
	return nil, fmt.Errorf("no environment %q in the repository: see wi env list", name)
}

// rpcPlacementEnv shows or changes a placement profile's environment: its
// profile, put back with the change.
func rpcPlacementEnv(ctx context.Context, cfg Config, jsonOut bool, action, name string, args []string, secret string, showValues bool) error {
	listed, err := cfg.API.Placements.ListPlacementProfiles(ctx, rpcRequest(cfg, &v1.ListPlacementProfilesRequest{}))
	if err != nil {
		return err
	}
	var profile *v1.PlacementProfile
	for _, p := range listed.Msg.Profiles {
		if p.Name == name {
			profile = p
		}
	}
	if profile == nil {
		return fmt.Errorf("placement profile %q not found", name)
	}
	if profile.Environment == nil {
		profile.Environment = map[string]string{}
	}
	if profile.EnvironmentSecrets == nil {
		profile.EnvironmentSecrets = map[string]string{}
	}
	switch action {
	case "list", "show":
		return rpcEmit(cfg, jsonOut, placementVariables(profile, listed.Msg.Revision, showValues))
	case "set":
		vars, err := envVariables(args, secret)
		if err != nil {
			return err
		}
		if len(vars) == 0 {
			return usageErr{errors.New("usage: wi env set --place PROFILE KEY=VALUE...")}
		}
		for _, v := range vars {
			delete(profile.Environment, v.Key)
			delete(profile.EnvironmentSecrets, v.Key)
			if v.Secret != "" {
				profile.EnvironmentSecrets[v.Key] = v.Secret
			} else {
				profile.Environment[v.Key] = v.Value
			}
		}
	case "unset":
		if len(args) == 0 {
			return usageErr{errors.New("usage: wi env unset --place PROFILE KEY...")}
		}
		for _, key := range args {
			delete(profile.Environment, key)
			delete(profile.EnvironmentSecrets, key)
		}
	default:
		return usageErr{fmt.Errorf("wi env %s takes a repository environment, not --place", action)}
	}
	value, err := cfg.API.Placements.PutPlacementProfile(ctx, rpcRequest(cfg, &v1.PutPlacementProfileRequest{Profile: profile, ExpectedRevision: &listed.Msg.Revision}))
	if err != nil {
		return err
	}
	for _, p := range value.Msg.Profiles {
		if p.Name == name {
			profile = p
		}
	}
	return rpcEmit(cfg, jsonOut, placementVariables(profile, value.Msg.Revision, showValues))
}

func renderEnvironments(w io.Writer, environments []*v1.Environment) {
	for _, e := range environments {
		line := e.Name
		if e.Description != "" {
			line += " — " + e.Description
		}
		fmt.Fprintln(w, line)
		variables := append([]string{}, e.Variables...)
		for _, key := range e.SecretVariables {
			variables = append(variables, key+" (secret)")
		}
		if len(variables) > 0 {
			fmt.Fprintf(w, "  variables: %s\n", strings.Join(variables, ", "))
		}
		if e.RequiredIsolation != "" && e.RequiredIsolation != "none" {
			fmt.Fprintf(w, "  isolation: %s at least\n", e.RequiredIsolation)
		}
		if len(e.Hosts) > 0 {
			fmt.Fprintf(w, "  hosts: %s\n", strings.Join(e.Hosts, ", "))
		}
		if len(e.ItemIds) > 0 {
			fmt.Fprintf(w, "  items: %s\n", strings.Join(e.ItemIds, ", "))
		}
	}
}
