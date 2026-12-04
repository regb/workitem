package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func rpcPrompt(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	action := "list"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	fs := newFlagSet("prompt "+action, cfg.Stderr)
	repo := fs.String("repo", "", "repository name or ID; omitted means global")
	file := fs.String("file", "", "read Markdown template from a file")
	stdin := fs.Bool("stdin", false, "read Markdown template from standard input")
	expanded := fs.Bool("expanded", false, "render the expanded body without creating an item")
	force := fs.Bool("force", false, "delete even if other templates include this template")
	about := fs.String("about", "", "with --expanded: render as for wi new --about ITEM (target.* variables)")
	itemFlag := fs.String("item", "", "with --expanded: render as for a message to ITEM (item.* variables)")
	var variables repeatFlag
	fs.Var(&variables, "var", "template input KEY=VALUE; repeatable")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	set := visitedFlags(fs)
	if action != "list" && action != "show" && action != "add" && action != "edit" && action != "remove" {
		return usageErr{fmt.Errorf("unknown prompt action %q", action)}
	}
	if (action == "list" && fs.NArg() != 0) || (action != "list" && fs.NArg() != 1) {
		return usageErr{errors.New("usage: wi prompt list | show NAME | add NAME | edit NAME | remove NAME [--repo REPO]")}
	}
	if (set["file"] || set["stdin"]) && action != "add" && action != "edit" {
		return usageErr{errors.New("--file and --stdin apply only to prompt add/edit")}
	}
	if (*expanded || len(variables) > 0) && action != "show" {
		return usageErr{errors.New("--expanded and --var apply only to prompt show")}
	}
	if (len(variables) > 0 || *about != "" || *itemFlag != "") && !*expanded {
		return usageErr{errors.New("--var, --about and --item require --expanded")}
	}
	if *force && action != "remove" {
		return usageErr{errors.New("--force applies only to prompt remove")}
	}
	repository := ""
	var err error
	if *repo != "" {
		repository, err = rpcRepository(ctx, cfg, *repo)
		if err != nil {
			return err
		}
	}
	name := fs.Arg(0)
	switch action {
	case "list":
		value, err := cfg.API.PromptTemplates.ListPromptTemplates(ctx, rpcRequest(cfg, &v1.ListPromptTemplatesRequest{RepositoryId: repository}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		for _, t := range value.Msg.Templates {
			scope := t.RepositoryId
			if scope == "" {
				scope = "global"
			}
			fmt.Fprintf(cfg.Stdout, "%s\t%s\n", t.Name, scope)
		}
		return nil
	case "show":
		if *expanded {
			values, err := parsePromptVariables(variables)
			if err != nil {
				return err
			}
			request := &v1.RenderPromptTemplateRequest{RepositoryId: repository, Template: &v1.PromptTemplateUse{Name: name, Variables: values}}
			for _, use := range []struct {
				selector string
				field    *string
			}{{*about, &request.AboutItemId}, {*itemFlag, &request.ItemId}} {
				if use.selector == "" {
					continue
				}
				id, err := rpcSelect(ctx, cfg, use.selector)
				if err != nil {
					return err
				}
				*use.field = id
			}
			value, err := cfg.API.PromptTemplates.RenderPromptTemplate(ctx, rpcRequest(cfg, request))
			if err != nil {
				return err
			}
			if jsonOut {
				return rpcEmit(cfg, true, value.Msg)
			}
			for _, warning := range value.Msg.Rendered.Warnings {
				fmt.Fprintln(cfg.Stderr, "warning: "+warning)
			}
			_, err = fmt.Fprint(cfg.Stdout, value.Msg.Rendered.Body)
			return err
		}
		value, err := cfg.API.PromptTemplates.GetPromptTemplate(ctx, rpcRequest(cfg, &v1.GetPromptTemplateRequest{Name: name, RepositoryId: repository}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		for _, input := range value.Msg.Template.Inputs {
			status := "required"
			if !input.Required {
				status = fmt.Sprintf("default %q", input.GetDefault())
			}
			fmt.Fprintf(cfg.Stdout, "input %s (%s, from %s): %s\n", input.Name, status, input.DeclaredIn, input.Description)
		}
		if len(value.Msg.Template.Inputs) > 0 {
			fmt.Fprintln(cfg.Stdout)
		}
		_, err = fmt.Fprint(cfg.Stdout, value.Msg.Template.Content)
		return err
	}
	current := &v1.PromptTemplate{Name: name, RepositoryId: repository}
	if action != "add" {
		value, err := cfg.API.PromptTemplates.GetPromptTemplate(ctx, rpcRequest(cfg, &v1.GetPromptTemplateRequest{Name: name, RepositoryId: repository, Exact: true}))
		if err != nil {
			return err
		}
		current = value.Msg.Template
	}
	if action == "remove" {
		value, err := cfg.API.PromptTemplates.DeletePromptTemplate(ctx, rpcRequest(cfg, &v1.DeletePromptTemplateRequest{Name: name, RepositoryId: repository, ExpectedRevision: current.Revision, Force: *force}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, true, value.Msg)
		}
		fmt.Fprintf(cfg.Stdout, "removed prompt %s\n", name)
		return nil
	}
	content, provided, err := schedulePrompt(cfg, "", *file, *stdin, map[string]bool{"prompt-file": set["file"], "stdin": set["stdin"]})
	if err != nil {
		return err
	}
	draft := ""
	if !provided {
		content, draft, err = editPromptDocument(ctx, cfg, current.Content)
		if err != nil {
			return err
		}
	}
	current.Content = content
	value, err := cfg.API.PromptTemplates.PutPromptTemplate(ctx, rpcRequest(cfg, &v1.PutPromptTemplateRequest{Template: current, ExpectedRevision: current.Revision}))
	if err != nil {
		if draft != "" {
			return fmt.Errorf("draft retained at %s: %w", draft, err)
		}
		return err
	}
	if draft != "" {
		os.RemoveAll(filepath.Dir(draft))
	}
	if jsonOut {
		return rpcEmit(cfg, true, value.Msg)
	}
	for _, warning := range value.Msg.Warnings {
		fmt.Fprintln(cfg.Stderr, "warning: "+warning)
	}
	fmt.Fprintf(cfg.Stdout, "saved prompt %s\n", name)
	return nil
}

func printPromptWarnings(cfg Config, jsonOut bool, warnings []string) {
	if !jsonOut {
		for _, warning := range warnings {
			fmt.Fprintln(cfg.Stderr, "warning: "+warning)
		}
	}
}

func editPromptDocument(ctx context.Context, cfg Config, content string) (string, string, error) {
	directory, err := os.MkdirTemp("", "wi-prompt-")
	if err != nil {
		return "", "", err
	}
	path := filepath.Join(directory, "prompt.md")
	fail := func(err error) (string, string, error) {
		return "", path, fmt.Errorf("draft retained at %s: %w", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		return fail(err)
	}
	editor := strings.TrimSpace(cfg.Env["VISUAL"])
	if editor == "" {
		editor = strings.TrimSpace(cfg.Env["EDITOR"])
	}
	if editor == "" {
		editor = "vi"
	}
	command := exec.CommandContext(ctx, "sh", "-c", editor+` "$@"`, "wi-prompt", path)
	command.Dir = cfg.CWD
	command.Env = editEnvironment(cfg.Env)
	command.Stdin = cfg.Stdin
	command.Stdout = cfg.Stderr
	command.Stderr = cfg.Stderr
	if err := command.Run(); err != nil {
		return fail(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return fail(errors.New("template draft must be a regular file of at most 4 MiB"))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fail(err)
	}
	return string(data), path, nil
}
