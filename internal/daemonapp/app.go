// Package daemonapp composes application use cases inside the daemon.
package daemonapp

import (
	"context"
	"fmt"
	"github.com/regb/workitem/internal/diskspace"
	"os"
	"strings"

	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/config"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/secrets"
	"github.com/regb/workitem/internal/slotdrivers/sandbox"
	"github.com/regb/workitem/internal/store"
	"github.com/regb/workitem/internal/tmux"
	"github.com/regb/workitem/internal/xdg"
	"path/filepath"
)

func New(ctx context.Context, server *coordinator.Server, paths xdg.Paths, cfg config.Config, host *plugin.Host, self string, env map[string]string) (*app.App, error) {
	return withClient(ctx, server.LocalClient(), paths, cfg, host, self, env, true)
}

// diskMonitor watches wi's data and state, and the home directory, where
// slot drivers keep their storage by default (Apple container's and
// colima's VM disks, Docker Desktop's).
func diskMonitor(paths xdg.Paths, env map[string]string) *diskspace.Monitor {
	watched := []string{paths.DataRoot, paths.DataStateRoot}
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if filepath.IsAbs(home) {
		watched = append(watched, home)
	}
	return &diskspace.Monitor{Paths: watched, Log: os.Stderr}
}

// Host composes a daemon-owned runtime child against its private host endpoint.
func Host(ctx context.Context, client *coordinator.Client, paths xdg.Paths, cfg config.Config, host *plugin.Host, self string, env map[string]string) (*app.App, error) {
	return withClient(ctx, client, paths, cfg, host, self, env, false)
}

func withClient(ctx context.Context, local *coordinator.Client, paths xdg.Paths, cfg config.Config, host *plugin.Host, self string, env map[string]string, seed bool) (*app.App, error) {
	native := store.New(paths.DataRoot)
	a := app.New(native, git.New("git"))
	a.DeepWorkConfig, a.ItemConfig, a.ListConfig, a.RepoConfig = cfg.DeepWork, cfg.Item, cfg.List, cfg.Repo
	a.AgentConfig, a.DriversConfig = cfg.Agent, cfg.Drivers
	a.Plugins, a.Tmux, a.SelfPath, a.Environment = host, tmux.New("tmux"), self, env
	a.AgentRuntimeStateRoot, a.AgentRuntimeSocketRoot = paths.DataStateRoot, paths.DataRuntimeRoot
	a.DataRoot = paths.DataRoot
	a.DiskSpace = diskMonitor(paths, env)
	a.Secrets = secrets.New(paths.DataRoot)
	// The daemon names its socket; a runtime host is told it, or finds it
	// where the daemon puts it by default.
	if socket := strings.TrimSpace(env[credential.APISocketVariable]); filepath.IsAbs(socket) {
		a.APISocketPath = socket
	} else if socket, err := coordinator.SocketPath(paths.RuntimeDir, paths.DataRoot); err == nil {
		a.APISocketPath = socket
	}
	for _, driver := range []string{"pi", "claude", "antigravity", "codex"} {
		a.BundledDriverCommands[driver] = app.BundledDriverCommand{Path: self, Args: []string{"internal-driver", driver}}
	}
	clients := configuredDriverClients(cfg, self, env)
	for name, client := range clients {
		a.ConversationBackends[name] = client
	}
	Bind(a, native, local)
	a.LoadAgentProfiles = local.AgentProfiles
	a.LoadAccounts = local.Accounts
	a.LoadPlacementProfiles = local.PlacementProfiles
	a.LoadPlacementSources = local.PlacementSources
	a.RememberPlacementSource = local.RememberPlacementSource
	profiles, err := local.PlacementProfiles(ctx)
	if err != nil {
		return nil, err
	}
	if seed && profiles.Owner == "" {
		profiles, err = local.ChangePlacementProfile(ctx, coordinator.ChangePlacementProfileCommand{InitializeOwner: true, Actor: model.SystemActor})
		if err != nil {
			return nil, err
		}
	}
	commands := map[string][]string{}
	for name, driver := range cfg.SlotDrivers {
		commands[name] = append([]string(nil), driver.Command...)
	}
	a.PlacementRegistry = &placement.Registry{Commands: commands, Environment: env, HostDir: filepath.Join(paths.DataRoot, "slot-driver-host"), SandboxDir: filepath.Join(paths.DataRoot, "sandboxes"), Protected: protectedPaths(paths), Owner: profiles.Owner, Secrets: a.Secrets.Resolve}
	discoverers := map[string]configDiscoverer{}
	for name, client := range clients {
		discoverers[name] = client
	}
	if err := func() error {
		if !seed {
			return nil
		}
		return seedAgentProfiles(ctx, local, discoverers, os.Stderr)
	}(); err != nil {
		return nil, fmt.Errorf("agent profiles: %w", err)
	}
	a.RepositoryEnvironment = func(ctx context.Context, id string) ([]model.EnvVar, error) {
		result, err := local.RepositoryEnvironment(ctx, id)
		return result.Environment.Vars, err
	}
	a.NamedEnvironment = func(ctx context.Context, id, name string) (model.RepositoryEnvironment, error) {
		result, err := local.NamedEnvironment(ctx, id, name)
		return result.Environment, err
	}
	host.ReadRepository = func(ctx context.Context, id string) (model.RepositorySettings, error) {
		result, err := local.RepositorySettings(ctx, id)
		return result.Settings, err
	}
	host.ListRepositories = func(ctx context.Context) ([]string, error) {
		repos, err := local.ListRepositories(ctx)
		ids := []string{}
		for _, repo := range repos {
			ids = append(ids, repo.ID)
		}
		return ids, err
	}
	a.Preparation = host.Preparation()
	return a, nil
}

// protectedPaths are what no sandbox profile setting may grant: the user's
// home directory and wi's own directories, the short socket fallback among
// them.
func protectedPaths(paths xdg.Paths) sandbox.Protected {
	roots := []string{}
	for _, root := range []string{paths.DataRoot, paths.ConfigRoot, paths.StateRoot, paths.DataStateRoot, paths.DataRuntimeRoot, paths.CacheRoot, filepath.Join("/tmp", fmt.Sprintf("wi-%d", os.Getuid()))} {
		if filepath.IsAbs(root) && filepath.Clean(root) != "/" {
			roots = append(roots, filepath.Clean(root))
		}
	}
	return sandbox.Protected{Home: paths.Home, Roots: roots}
}
