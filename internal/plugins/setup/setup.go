// Package setup supplies the bundled plugin that runs a repository's setup
// command in each claimed checkout, after its files are copied and before the
// agent starts.
package setup

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/config"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/options"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/plugins/files"
	"github.com/regb/workitem/internal/repofiles"
)

// Order runs setup after the files plugin copied the repository's files.
const Order = files.Order + 10

func Definition() options.Definition {
	min, max := int64(10), int64(7200)
	return options.Definition{Name: "setup", Options: []options.Option{
		{Name: "run", Type: "string", Default: "", Repository: true, Description: "Setup command run in each new checkout; replaces the one the repository declares."},
		{Name: "trust", Type: "string", Default: "never", Choices: []string{"never", "always"}, Repository: true, Description: "Whether to run the setup command declared in the repository's .config/wi.toml."},
		{Name: "timeout_seconds", Type: "integer", Default: int64(600), Min: &min, Max: &max, Repository: true, Description: "Time a setup command may take before it is stopped."},
	}}
}

func New() plugin.Hooks {
	return plugin.Hooks{Name: "setup", SetupCheckout: run, SetupOrder: Order}
}

func run(ctx context.Context, request plugin.SetupRequest, settings map[string]any) ([]string, error) {
	command, _ := settings["run"].(string)
	command = strings.TrimSpace(command)
	if command == "" {
		declared, err := DeclaredCommand(ctx, request.RepositoryRoot, request.DefaultBranch)
		if err != nil {
			return nil, err
		}
		if declared == "" {
			return nil, nil
		}
		if trust, _ := settings["trust"].(string); trust != "always" {
			return []string{"the repository declares a setup command in .config/wi.toml that was not run; run it with `wi repo settings set NAME plugins.setup.trust always`, or set your own with plugins.setup.run"}, nil
		}
		command = declared
	}
	if request.Exec == nil || request.Put == nil {
		return nil, fmt.Errorf("slot exec and put capabilities are required")
	}
	// Exclude before creating anything. The pattern survives interrupted setup.
	if err := repofiles.UpdateExclude(ctx, request.RepositoryRoot, request.FilesDir); err != nil {
		return nil, err
	}
	staged := ".wi-setup-files-" + rand.Text()
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := execCommand(cleanupCtx, request, []string{"rm", "-rf", "--", staged}, nil); err != nil {
			fmt.Fprintf(request.Log, "warning: remove staged setup files: %s\n", err)
		}
	}()
	if err := stageFiles(ctx, request, staged); err != nil {
		return nil, err
	}
	env := maps.Clone(request.Environment)
	if env == nil {
		env = map[string]string{}
	}
	// WI_WORKTREE is the slot's path, never the daemon's checkout path.
	env["WI_FILES"] = path.Join(env["WI_WORKTREE"], staged)
	timeout := 600 * time.Second
	if seconds := integer(settings["timeout_seconds"]); seconds > 0 {
		timeout = time.Duration(seconds) * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	fmt.Fprintf(request.Log, "$ %s\n", command)
	entries := make([]string, 0, len(env))
	for key, value := range env {
		entries = append(entries, key+"="+value)
	}
	sort.Strings(entries)
	if err := execCommand(runCtx, request, []string{"/bin/sh", "-c", command}, entries); err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("command did not finish within %s", timeout)
		}
		return nil, fmt.Errorf("command failed: %w", err)
	}
	return nil, nil
}

// DeclaredCommand reads the setup command a repository declares on its
// default branch, so a branch cannot change what runs.
func DeclaredCommand(ctx context.Context, root, branch string) (string, error) {
	if root == "" || branch == "" {
		return "", nil
	}
	content, err := gitpkg.New("git").ReadBlob(ctx, root, "refs/heads/"+branch, config.ProjectConfigRelativePath)
	if err != nil {
		// No project configuration on the default branch declares nothing.
		return "", nil
	}
	project, _, err := config.ReadProject(strings.NewReader(content))
	if err != nil {
		return "", fmt.Errorf("read %s on %s: %w", config.ProjectConfigRelativePath, branch, err)
	}
	return strings.TrimSpace(project.Workspace.Setup.Run), nil
}

// stageFiles uploads into the slot, so setup never sees wi's own storage.
func stageFiles(ctx context.Context, request plugin.SetupRequest, dir string) error {
	if err := execCommand(ctx, request, []string{"mkdir", "-m", "700", "--", dir}, nil); err != nil {
		return err
	}
	stored, err := repofiles.List(request.FilesDir)
	if err != nil {
		return fmt.Errorf("read repository files: %w", err)
	}
	for _, file := range stored {
		content, err := repofiles.Read(request.FilesDir, file.Path)
		if err == nil {
			err = request.Put(ctx, path.Join(dir, file.Path), content, 0o600)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func execCommand(ctx context.Context, request plugin.SetupRequest, argv, env []string) error {
	if env == nil {
		env = []string{}
		for key, value := range request.Environment {
			env = append(env, key+"="+value)
		}
		sort.Strings(env)
	}
	code, err := request.Exec(ctx, contract.ExecRequest{Argv: argv, Environment: env, Stdout: request.Log, Stderr: request.Log, StopProcessGroup: true})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("exit status %d", code)
	}
	return nil
}

func integer(value any) int64 {
	switch n := value.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case json.Number:
		v, _ := n.Int64()
		return v
	}
	return 0
}
