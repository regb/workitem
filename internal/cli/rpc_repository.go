package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/repofiles"
)

// repoArgs takes an optional positional selector before exactly n operands.
// An explicit --repo leaves all positional arguments as operands.
func repoArgs(selector string, pos []string, n int) (string, []string, error) {
	if selector == "" && len(pos) == n+1 {
		selector, pos = pos[0], pos[1:]
	}
	if len(pos) != n {
		return "", nil, usageErr{errors.New("wrong number of arguments")}
	}
	return selector, pos, nil
}

func rpcRepo(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	if len(args) == 0 {
		return usageErr{errors.New("repo requires a command")}
	}
	action := args[0]
	switch action {
	case "settings":
		return rpcRepoSettings(ctx, args[1:], cfg, jsonOut)
	case "files":
		return rpcRepoFiles(ctx, args[1:], cfg, jsonOut)
	case "env":
		return rpcRepoEnv(ctx, args[1:], cfg, jsonOut)
	case "remote", "upstream":
		return rpcRepoUpstream(ctx, action, args[1:], cfg, jsonOut)
	}
	// Run prints usage errors using the same help topic as -h.
	fs := newFlagSet("repo "+action, io.Discard)
	var selected, source, branch, upstream, upstreamBranch string
	var all, local, fetch, merge, continuing, abort, reset, confirm bool
	operands := 0
	switch action {
	case "list":
		fs.BoolVar(&all, "all", false, "include archived")
	case "add":
		fs.StringVar(&source, "from", "", "source")
		fs.StringVar(&branch, "branch", "", "integration branch")
		fs.StringVar(&upstream, "upstream", "", "upstream URL")
		fs.StringVar(&upstreamBranch, "upstream-branch", "", "upstream branch")
		fs.BoolVar(&local, "local", false, "no upstream")
	case "show", "archive", "restore":
	case "rename":
		operands = 1
	case "status":
		fs.BoolVar(&fetch, "fetch", false, "fetch upstream")
	case "sync":
		fs.BoolVar(&merge, "merge", false, "merge divergence")
		fs.BoolVar(&continuing, "continue", false, "continue merge")
		fs.BoolVar(&abort, "abort", false, "abort merge")
		fs.BoolVar(&reset, "reset-to-upstream", false, "reset integration branch")
		fs.BoolVar(&confirm, "yes", false, "confirm reset")
	default:
		return usageErr{fmt.Errorf("unknown repository action %q", action)}
	}
	if action != "list" && action != "add" {
		fs.StringVar(&selected, "repo", "", "repository")
	}
	if err := rpcParse(fs, args[1:]); err != nil {
		return err
	}
	if action == "list" {
		if fs.NArg() != 0 {
			return usageErr{errors.New("repo list does not take a repository selector")}
		}
		value, err := cfg.API.Repositories.ListRepositories(ctx, rpcRequest(cfg, &v1.ListRepositoriesRequest{IncludeArchived: all}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	if action == "add" {
		if fs.NArg() != 1 || source == "" {
			return usageErr{errors.New("repo add requires one name and --from SOURCE")}
		}
		if local && upstream != "" {
			return usageErr{errors.New("choose either --local or --upstream")}
		}
		if !filepath.IsAbs(source) && !strings.Contains(source, ":") {
			source = filepath.Join(cfg.CWD, source)
		}
		value, err := cfg.API.Repositories.AddRepository(ctx, rpcRequest(cfg, &v1.AddRepositoryRequest{Name: fs.Arg(0), Source: source, Branch: branch, Local: local, UpstreamUrl: upstream, UpstreamBranch: upstreamBranch}))
		if err != nil {
			return err
		}
		value.Msg.Job, err = rpcWaitJob(ctx, cfg, value.Msg.Job, jsonOut)
		if err != nil {
			return err
		}
		if value.Msg.Job != nil && value.Msg.Job.RepositoryId != "" {
			repo, err := cfg.API.Repositories.GetRepository(ctx, rpcRequest(cfg, &v1.GetRepositoryRequest{RepositoryId: value.Msg.Job.RepositoryId}))
			if err != nil {
				return err
			}
			value.Msg.Repository = repo.Msg.Repository
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	selector, pos, err := repoArgs(selected, fs.Args(), operands)
	if err != nil {
		return err
	}
	mode := v1.SyncMode_SYNC_MODE_FAST_FORWARD
	for _, choice := range []struct {
		chosen bool
		mode   v1.SyncMode
	}{
		{merge, v1.SyncMode_SYNC_MODE_MERGE},
		{continuing, v1.SyncMode_SYNC_MODE_CONTINUE},
		{abort, v1.SyncMode_SYNC_MODE_ABORT},
		{reset, v1.SyncMode_SYNC_MODE_RESET_TO_UPSTREAM},
	} {
		if choice.chosen {
			if mode != v1.SyncMode_SYNC_MODE_FAST_FORWARD {
				return usageErr{errors.New("choose only one sync mode")}
			}
			mode = choice.mode
		}
	}
	if reset != confirm {
		return usageErr{errors.New("--reset-to-upstream and --yes must be used together")}
	}
	repo, err := rpcRepository(ctx, cfg, selector)
	if err != nil {
		return err
	}
	switch action {
	case "show":
		value, err := cfg.API.Repositories.GetRepository(ctx, rpcRequest(cfg, &v1.GetRepositoryRequest{RepositoryId: repo}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "rename":
		value, err := cfg.API.Repositories.RenameRepository(ctx, rpcRequest(cfg, &v1.RenameRepositoryRequest{RepositoryId: repo, Name: pos[0]}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "archive":
		value, err := cfg.API.Repositories.ArchiveRepository(ctx, rpcRequest(cfg, &v1.ArchiveRepositoryRequest{RepositoryId: repo}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "restore":
		value, err := cfg.API.Repositories.RestoreRepository(ctx, rpcRequest(cfg, &v1.RestoreRepositoryRequest{RepositoryId: repo}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "status":
		value, err := cfg.API.Repositories.GetRepositoryStatus(ctx, rpcRequest(cfg, &v1.GetRepositoryStatusRequest{RepositoryId: repo, Fetch: fetch}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "sync":
		value, err := cfg.API.Repositories.SyncRepository(ctx, rpcRequest(cfg, &v1.SyncRepositoryRequest{RepositoryId: repo, Mode: mode, Confirm: confirm}))
		if err != nil {
			return err
		}
		value.Msg.Job, err = rpcWaitJob(ctx, cfg, value.Msg.Job, jsonOut)
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	return usageErr{fmt.Errorf("unknown repository action %q", action)}
}
func rpcRepoUpstream(ctx context.Context, command string, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("repo upstream", io.Discard)
	selected := fs.String("repo", "", "repository")
	branch := fs.String("branch", "", "upstream branch")
	clear := fs.Bool("clear", false, "clear upstream")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	pos := fs.Args()
	show := false
	// Preserve action-style forms under remote. With upstream, `set URL`
	// is the documented positional form for a repository named "set".
	if len(pos) > 0 && !*clear {
		switch {
		case pos[0] == "set" && (command == "remote" || *selected != ""):
			pos = pos[1:]
		case (command == "remote" || len(pos) == 1) && pos[0] == "show":
			show, pos = true, pos[1:]
		case (command == "remote" || len(pos) == 1) && (pos[0] == "clear" || pos[0] == "unset"):
			*clear, pos = true, pos[1:]
		}
	}
	operands := 1
	if *clear || show {
		if *branch != "" {
			return usageErr{errors.New("--branch requires an upstream URL")}
		}
		operands = 0
	}
	selector, pos, err := repoArgs(*selected, pos, operands)
	if err != nil {
		return err
	}
	url := ""
	if operands == 1 {
		url = pos[0]
		if url == "" {
			return usageErr{errors.New("upstream URL required; use --clear to remove tracking")}
		}
	}
	repo, err := rpcRepository(ctx, cfg, selector)
	if err != nil {
		return err
	}
	if show {
		value, err := cfg.API.Repositories.GetRepository(ctx, rpcRequest(cfg, &v1.GetRepositoryRequest{RepositoryId: repo}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	value, err := cfg.API.Repositories.SetUpstream(ctx, rpcRequest(cfg, &v1.SetUpstreamRequest{RepositoryId: repo, Url: url, Branch: *branch}))
	if err != nil {
		return err
	}
	return rpcEmit(cfg, jsonOut, value.Msg)
}
func rpcSetting(value any) *v1.SettingValue {
	switch v := value.(type) {
	case string:
		return &v1.SettingValue{Value: &v1.SettingValue_StringValue{StringValue: v}}
	case bool:
		return &v1.SettingValue{Value: &v1.SettingValue_BoolValue{BoolValue: v}}
	case float64:
		return &v1.SettingValue{Value: &v1.SettingValue_IntValue{IntValue: int32(v)}}
	case []any:
		list := []string{}
		for _, entry := range v {
			list = append(list, fmt.Sprint(entry))
		}
		return &v1.SettingValue{Value: &v1.SettingValue_ListValue{ListValue: &v1.StringList{Values: list}}}
	}
	return nil
}
func rpcRepoSettings(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	action := "show"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	fs := newFlagSet("repo settings "+action, io.Discard)
	selected := fs.String("repo", "", "repository")
	var sensitive bool
	var operands int
	switch action {
	case "show":
		fs.BoolVar(&sensitive, "show-sensitive", false, "include secrets")
	case "set":
		operands = 2
	case "unset":
		operands = 1
	default:
		return usageErr{fmt.Errorf("unknown repository settings action %q", action)}
	}
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	selector, pos, err := repoArgs(*selected, fs.Args(), operands)
	if err != nil {
		return err
	}
	repo, err := rpcRepository(ctx, cfg, selector)
	if err != nil {
		return err
	}
	if action == "show" {
		value, err := cfg.API.Repositories.GetRepositorySettings(ctx, rpcRequest(cfg, &v1.GetRepositorySettingsRequest{RepositoryId: repo, ShowSensitive: sensitive}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	current, err := cfg.API.Repositories.GetRepositorySettings(ctx, rpcRequest(cfg, &v1.GetRepositorySettingsRequest{RepositoryId: repo}))
	if err != nil {
		return err
	}
	key := pos[0]
	if action == "unset" {
		value, err := cfg.API.Repositories.UnsetRepositorySetting(ctx, rpcRequest(cfg, &v1.UnsetRepositorySettingRequest{RepositoryId: repo, Key: key, ExpectedRevision: current.Msg.Revision}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	var typed any
	if json.Unmarshal([]byte(pos[1]), &typed) != nil {
		typed = pos[1]
	}
	value, err := cfg.API.Repositories.SetRepositorySetting(ctx, rpcRequest(cfg, &v1.SetRepositorySettingRequest{RepositoryId: repo, Key: key, Value: rpcSetting(typed), ExpectedRevision: current.Msg.Revision}))
	if err != nil {
		return err
	}
	return rpcEmit(cfg, jsonOut, value.Msg)
}
func rpcRepoFiles(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	action := "list"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	fs := newFlagSet("repo files "+action, io.Discard)
	selected := fs.String("repo", "", "repository")
	var from, as string
	operands := 1
	switch action {
	case "list":
		operands = 0
	case "add", "put":
		fs.StringVar(&from, "from", "", "source file or - for stdin")
		fs.StringVar(&as, "as", "", "checkout path")
	case "cat", "read", "remove", "delete":
	default:
		return usageErr{fmt.Errorf("unknown repository files action %q", action)}
	}
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	selector, pos, err := repoArgs(*selected, fs.Args(), operands)
	if err != nil {
		return err
	}
	var path string
	if operands != 0 {
		path = pos[0]
		if as != "" {
			if from != "" {
				return usageErr{errors.New("choose either --from or --as")}
			}
			from, path = path, as
		}
		if err := repofiles.ValidPath(path); err != nil {
			return usageErr{err}
		}
	}
	repo, err := rpcRepository(ctx, cfg, selector)
	if err != nil {
		return err
	}
	if action == "list" {
		value, err := cfg.API.Repositories.ListRepositoryFiles(ctx, rpcRequest(cfg, &v1.ListRepositoryFilesRequest{RepositoryId: repo}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	}
	switch action {
	case "add", "put":
		content, err := readRepoFileSource(cfg, from, path)
		if err != nil {
			return err
		}
		value, err := cfg.API.Repositories.PutRepositoryFile(ctx, rpcRequest(cfg, &v1.PutRepositoryFileRequest{RepositoryId: repo, Path: path, Content: content}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "remove", "delete":
		value, err := cfg.API.Repositories.DeleteRepositoryFile(ctx, rpcRequest(cfg, &v1.DeleteRepositoryFileRequest{RepositoryId: repo, Path: path}))
		if err != nil {
			return err
		}
		return rpcEmit(cfg, jsonOut, value.Msg)
	case "cat", "read":
		value, err := cfg.API.Repositories.ReadRepositoryFile(ctx, rpcRequest(cfg, &v1.ReadRepositoryFileRequest{RepositoryId: repo, Path: path}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		_, err = cfg.Stdout.Write(value.Msg.Content)
		return err
	}
	return usageErr{fmt.Errorf("unknown file action %q", action)}
}
func readRepoFileSource(cfg Config, from, path string) ([]byte, error) {
	var reader io.Reader = cfg.Stdin
	if from != "-" {
		if from == "" {
			from = path
		}
		if !filepath.IsAbs(from) {
			from = filepath.Join(cfg.CWD, from)
		}
		info, err := os.Stat(from)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file; use --from - to read stdin", from)
		}
		file, err := os.Open(from)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		reader = file
	}
	content, err := io.ReadAll(io.LimitReader(reader, repofiles.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > repofiles.MaxBytes {
		return nil, fmt.Errorf("repository files must be at most %d bytes", repofiles.MaxBytes)
	}
	return content, nil
}

func rpcRepoEnv(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	action := "show"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	fs := newFlagSet("repo env "+action, io.Discard)
	selected := fs.String("repo", "", "repository")
	listing := action == "list" || action == "show"
	var showValues bool
	if listing {
		fs.BoolVar(&showValues, "show-values", false, "show environment values")
		fs.BoolVar(&showValues, "show-sensitive", false, "show environment values")
	}
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	selector, pos := *selected, fs.Args()
	r := &v1.UpdateEnvironmentRequest{}
	var err error
	switch action {
	case "list", "show":
		selector, _, err = repoArgs(selector, pos, 0)
	case "unset":
		selector, r.Unset, err = repoArgs(selector, pos, 1)
		if err == nil {
			if err := model.ValidEnvKey(r.Unset[0]); err != nil {
				return usageErr{err}
			}
		}
	case "set":
		// Repository names and IDs cannot contain '='.
		if selector == "" && len(pos) > 0 && !strings.Contains(pos[0], "=") {
			selector, pos = pos[0], pos[1:]
		}
		if len(pos) == 0 {
			return usageErr{errors.New("at least one KEY=VALUE is required")}
		}
		vars := make([]model.EnvVar, 0, len(pos))
		for _, arg := range pos {
			key, value, ok := strings.Cut(arg, "=")
			if !ok {
				return usageErr{errors.New("variables use KEY=VALUE")}
			}
			vars = append(vars, model.EnvVar{Key: key, Value: value})
			r.Set = append(r.Set, &v1.EnvironmentVariable{Key: key, Value: value})
		}
		if err := model.ValidEnv(vars); err != nil {
			return usageErr{err}
		}
	default:
		return usageErr{fmt.Errorf("unknown repository env action %q", action)}
	}
	if err != nil {
		return err
	}
	repo, err := rpcRepository(ctx, cfg, selector)
	if err != nil {
		return err
	}
	current, err := cfg.API.Repositories.GetEnvironment(ctx, rpcRequest(cfg, &v1.GetEnvironmentRequest{RepositoryId: repo}))
	if err != nil {
		return err
	}
	if listing {
		if !showValues {
			for _, variable := range current.Msg.Variables {
				variable.Value = "[redacted]"
			}
		}
		return rpcEmit(cfg, jsonOut, current.Msg)
	}
	r.RepositoryId = repo
	r.ExpectedRevision = current.Msg.Revision
	value, err := cfg.API.Repositories.UpdateEnvironment(ctx, rpcRequest(cfg, r))
	if err != nil {
		return err
	}
	return rpcEmit(cfg, jsonOut, value.Msg)
}
