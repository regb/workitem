package app

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/regb/workitem/internal/agent"
	agentcore "github.com/regb/workitem/internal/app/core/primaryagent"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/plugin"
)

func exactRuntimeEnvironment(environment map[string]string) []string {
	return agentcore.MergeEnvironment(nil, environment)
}

// baseRuntimeEnvironment selects the caller/server base, then lets registered
// sanitizers remove inherited project values before enforcing host identity.
func (a *App) baseRuntimeEnvironment(ctx context.Context, mode agent.Mode, subject plugin.Subject) (map[string]string, []string, []string, error) {
	var global map[string]string
	if mode == agent.ModeTUI && a.Tmux != nil {
		if candidate, err := a.Tmux.GlobalEnvironment(ctx); err == nil && len(candidate) > 0 {
			global = candidate
		}
	}
	own := a.ownEnvironment()
	if len(global) == 0 {
		global = own
	}
	global, scrub, warnings, err := a.Preparation.Environment(ctx, "sanitize", plugin.EnvironmentRequest{Subject: subject, Values: global, Source: a.ownEnvironment()})
	if err != nil {
		return nil, nil, warnings, err
	}
	for key := range global {
		if key == "TMUX" || key == "TMUX_PANE" || key == "PI_SESSION_ID" || key == "PI_CODING_AGENT_SESSION_DIR" || strings.HasPrefix(key, "WI_") {
			scrub = append(scrub, key)
			delete(global, key)
		}
	}
	if _, ok := global["PATH"]; !ok {
		global["PATH"] = a.ownEnvironment()["PATH"]
	}
	return global, scrub, warnings, nil
}

// ownEnvironment is a fresh copy of the daemon's environment.
func (a *App) ownEnvironment() map[string]string {
	if a.Environment == nil {
		return envFromSlice(os.Environ())
	}
	return maps.Clone(a.Environment)
}

func envFromSlice(entries []string) map[string]string {
	env := map[string]string{}
	for _, entry := range entries {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	return env
}

// agentRuntimeEnvironment returns the complete environment for an item runtime.
// Launchers must use it as a replacement, never as an overlay on their own
// process environment.
func (a *App) agentRuntimeEnvironment(ctx context.Context, m model.Manifest, mode agent.Mode) (map[string]string, []string, []string, error) {
	subject := plugin.Subject{ItemID: m.ID, RepositoryID: m.Repository.ID, Mode: string(mode)}
	if claim := m.Checkout.Claim; claim != nil {
		// Plugins such as direnv read the checkout's files on the host.
		subject.CheckoutPath = a.checkoutHostPath(m)
		subject.ClaimID = claim.ID
		subject.Generation = claim.Generation
	}
	base, scrub, warnings, err := a.baseRuntimeEnvironment(ctx, mode, subject)
	if err != nil {
		return nil, scrub, warnings, err
	}
	if err := a.applyRepositoryEnvironment(ctx, m.Repository.ID, base); err != nil {
		return nil, scrub, warnings, err
	}
	overrides, removed, runtimeWarnings, err := a.Preparation.Environment(ctx, "runtime", plugin.EnvironmentRequest{Subject: subject, Values: base})
	warnings = append(warnings, runtimeWarnings...)
	scrub = append(scrub, removed...)
	if err != nil {
		return nil, scrub, warnings, err
	}
	base = overrides
	// The placement's variables apply last: they say how anything run in
	// this placement acts (the login gh uses, say), whatever the checkout's
	// .envrc or the daemon's environment set.
	for key, value := range placementEnvironment(m) {
		base[key] = value
	}
	// A long-lived tmux server may predate installation of wi. Keep the
	// running executable discoverable without importing another item's PATH
	// or secrets from the caller. Apply after extensions so they cannot hide wi.
	if self := strings.TrimSpace(a.SelfPath); filepath.IsAbs(self) {
		directory := filepath.Dir(self)
		entries := filepath.SplitList(base["PATH"])
		if !slices.Contains(entries, directory) {
			if base["PATH"] == "" {
				base["PATH"] = directory
			} else {
				base["PATH"] = directory + string(os.PathListSeparator) + base["PATH"]
			}
		}
	}
	if mode == agent.ModeTUI && a.Tmux != nil {
		if current, inspectErr := a.Tmux.SessionEnvironment(ctx, m.TerminalSessionName()); inspectErr == nil {
			remove := make(map[string]bool, len(scrub)+len(current))
			for _, key := range scrub {
				remove[key] = true
			}
			for key := range current {
				if _, present := base[key]; !present {
					remove[key] = true
				}
			}
			scrub = scrub[:0]
			for key := range remove {
				scrub = append(scrub, key)
			}
			slices.Sort(scrub)
		}
	}
	// An agent in an enclosing slot cannot find the daemon from the slot's
	// own home and runtime directories; it is told where its socket is.
	if c := m.Checkout.Claim; c != nil && workspacecore.Enclosing(*c) && a.APISocketPath != "" {
		base[credential.APISocketVariable] = a.APISocketPath
	}
	return base, scrub, warnings, nil
}

// placementEnvironment is the environment pinned on the item's claim from
// its placement profile.
func placementEnvironment(m model.Manifest) map[string]string {
	if c := m.Checkout.Claim; c != nil && c.Placement != nil {
		return c.Placement.Environment
	}
	return nil
}

// placementSecrets is the claim's mapping of environment variables to the
// names of stored secrets, pinned from its placement profile.
func placementSecrets(m model.Manifest) map[string]string {
	if c := m.Checkout.Claim; c != nil && c.Placement != nil {
		return c.Placement.EnvironmentSecrets
	}
	return nil
}

// checkPlacementSecrets confirms that every secret the item's placement
// names is set, failing with a precondition that names the first one that
// is not.
func (a *App) checkPlacementSecrets(m model.Manifest) error {
	mapping := placementSecrets(m)
	if len(mapping) == 0 {
		return nil
	}
	if a.Secrets == nil {
		return apperr.Preconditionf("placement profile %s names secrets, and this daemon has no secret store", m.PlacementProfileName())
	}
	if err := a.Secrets.Check(mapping); err != nil {
		return fmt.Errorf("placement profile %s: %w", m.PlacementProfileName(), err)
	}
	return nil
}

// CheckPlacementSecrets confirms, before an agent is started, that every
// secret the item's placement names is set.
func (a *App) CheckPlacementSecrets(ctx context.Context, opts ResolveOptions) error {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil {
		return err
	}
	return a.checkPlacementSecrets(m)
}

// resolvePlacementSecrets reads the values of the secrets the item's
// placement names, for its agent's environment only: never a claim, a
// runtime record, a log, a tmux session or a command line.
func (a *App) resolvePlacementSecrets(m model.Manifest) (map[string]string, error) {
	mapping := placementSecrets(m)
	if len(mapping) == 0 {
		return nil, nil
	}
	if a.Secrets == nil {
		return nil, apperr.Preconditionf("placement profile %s names secrets, and this runtime has no secret store", m.PlacementProfileName())
	}
	values, err := a.Secrets.Resolve(mapping)
	if err != nil {
		return nil, fmt.Errorf("placement profile %s: %w", m.PlacementProfileName(), err)
	}
	return values, nil
}

// withVariables is env, a process environment, with values set over it.
func withVariables(env []string, values map[string]string) []string {
	if len(values) == 0 {
		return env
	}
	out := make([]string, 0, len(env)+len(values))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := values[key]; !replaced {
			out = append(out, entry)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		out = append(out, key+"="+values[key])
	}
	return out
}

// explicitVariableNames names the variables set on purpose for an item's
// processes, which cross into an enclosing slot: its repository's and its
// placement's.
func (a *App) explicitVariableNames(ctx context.Context, m model.Manifest) ([]string, error) {
	names, err := a.repositoryVariableNames(ctx, m.Repository.ID)
	if err != nil {
		return nil, err
	}
	for name := range placementEnvironment(m) {
		names = append(names, name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// repositoryVariableNames names a repository's environment variables, which
// cross into an enclosing slot on purpose.
func (a *App) repositoryVariableNames(ctx context.Context, repositoryID string) ([]string, error) {
	if a.RepositoryEnvironment == nil || repositoryID == "" {
		return nil, nil
	}
	vars, err := a.RepositoryEnvironment(ctx, repositoryID)
	if err != nil {
		return nil, fmt.Errorf("read the repository's environment variables: %w", err)
	}
	names := make([]string, 0, len(vars))
	for _, v := range vars {
		names = append(names, v.Key)
	}
	return names, nil
}

// applyRepositoryEnvironment sets the repository's environment variables in
// env. Runtime extensions such as direnv apply after it, so a repository's
// .envrc can build on them.
func (a *App) applyRepositoryEnvironment(ctx context.Context, repositoryID string, env map[string]string) error {
	if a.RepositoryEnvironment == nil || repositoryID == "" {
		return nil
	}
	vars, err := a.RepositoryEnvironment(ctx, repositoryID)
	if err != nil {
		return fmt.Errorf("read the repository's environment variables: %w", err)
	}
	for _, v := range vars {
		env[v.Key] = v.Value
	}
	return nil
}
