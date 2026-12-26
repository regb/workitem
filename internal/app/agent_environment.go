package app

import (
	"context"
	"errors"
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
	"github.com/regb/workitem/internal/secrets"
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
	vars, err := a.resolveItemVariables(ctx, m)
	if err != nil {
		return nil, scrub, warnings, err
	}
	// Plugins (direnv) see wi's variables, so a checkout's .envrc can build
	// on them, but apply under them: what wi was configured to set wins over
	// what the daemon's environment or a plugin sets.
	maps.Copy(base, vars.Values)
	overrides, removed, runtimeWarnings, err := a.Preparation.Environment(ctx, "runtime", plugin.EnvironmentRequest{Subject: subject, Values: base})
	warnings = append(warnings, runtimeWarnings...)
	scrub = append(scrub, removed...)
	if err != nil {
		return nil, scrub, warnings, err
	}
	base = overrides
	maps.Copy(base, vars.Values)
	// A variable wi sets from a secret gets its value only in the process
	// that starts, never here, which is also the TUI's session environment.
	for key := range vars.Secrets {
		delete(base, key)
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

// itemVariables is what wi sets for an item's processes, decided per key
// across its layers: its placement's environment, its repository's default
// environment, then the named environment the item holds. A later layer
// wins whether it sets a value or names a secret. The agent's account
// applies over all of them, for its driver only.
type itemVariables struct {
	// Values are the plain variables.
	Values map[string]string
	// Secrets map variables to the stored secrets whose values they take
	// as a process starts; Sources say which layer named each.
	Secrets map[string]string
	Sources map[string]string
	// Environment is the named environment the item holds, if any.
	Environment *model.RepositoryEnvironment
}

// Names are the variables wi sets on purpose, which cross into an
// enclosing slot.
func (v itemVariables) Names() []string {
	names := slices.Collect(maps.Keys(v.Values))
	names = append(names, slices.Collect(maps.Keys(v.Secrets))...)
	slices.Sort(names)
	return slices.Compact(names)
}

func (v *itemVariables) set(source string, vars []model.EnvVar) {
	for _, entry := range vars {
		if entry.Secret != "" {
			delete(v.Values, entry.Key)
			v.Secrets[entry.Key] = entry.Secret
			v.Sources[entry.Key] = source
			continue
		}
		delete(v.Secrets, entry.Key)
		delete(v.Sources, entry.Key)
		v.Values[entry.Key] = entry.Value
	}
}

// resolveItemVariables reads the item's layers. It fails, without falling
// back, when the environment the item holds no longer exists. Every process
// wi starts for an item gets its variables from here.
func (a *App) resolveItemVariables(ctx context.Context, m model.Manifest) (itemVariables, error) {
	out := itemVariables{Values: map[string]string{}, Secrets: map[string]string{}, Sources: map[string]string{}}
	placement := "placement profile " + m.PlacementProfileName()
	for key, value := range placementEnvironment(m) {
		out.Values[key] = value
	}
	for key, secret := range placementSecrets(m) {
		delete(out.Values, key)
		out.Secrets[key], out.Sources[key] = secret, placement
	}
	if a.RepositoryEnvironment != nil && m.Repository.ID != "" {
		vars, err := a.RepositoryEnvironment(ctx, m.Repository.ID)
		if err != nil {
			return out, fmt.Errorf("read the repository's environment variables: %w", err)
		}
		out.set("repository "+m.Repository.Name+"'s variables", vars)
	}
	if m.Environment != "" {
		if a.NamedEnvironment == nil {
			return out, apperr.Preconditionf("item %s holds environment %s, and this runtime cannot read environments", m.ID, m.Environment)
		}
		environment, err := a.NamedEnvironment(ctx, m.Repository.ID, m.Environment)
		if errors.Is(err, apperr.NotFound) {
			return out, apperr.Preconditionf("item %s holds environment %s, which repository %s no longer has: choose another with wi edit --env, or none with --no-env", m.ID, m.Environment, m.Repository.Name)
		}
		if err != nil {
			return out, fmt.Errorf("read environment %s: %w", m.Environment, err)
		}
		out.set("environment "+m.Environment, environment.Vars)
		out.Environment = &environment
	}
	return out, nil
}

// checkItemEnvironment confirms that the item may start with its variables:
// they resolve, and every secret its layers name is set.
func (a *App) checkItemEnvironment(ctx context.Context, m model.Manifest) error {
	vars, err := a.resolveItemVariables(ctx, m)
	if err != nil {
		return err
	}
	_, err = a.secretValues(vars)
	return err
}

// secretValues reads the values of the secrets the item's layers name.
func (a *App) secretValues(vars itemVariables) (map[string]string, error) {
	if len(vars.Secrets) == 0 {
		return map[string]string{}, nil
	}
	if a.Secrets == nil {
		return nil, apperr.Preconditionf("the item's variables refer to secrets, and this daemon has no secret store")
	}
	values, err := a.Secrets.Resolve(vars.Secrets)
	var missing *secrets.MissingError
	if errors.As(err, &missing) {
		return nil, fmt.Errorf("%s: %w", vars.Sources[missing.Variable], err)
	}
	return values, err
}

// applyItemSecrets sets in env, a starting process's environment, the
// values of the secrets the item's variables name.
func (a *App) applyItemSecrets(ctx context.Context, m model.Manifest, env map[string]string) error {
	vars, err := a.resolveItemVariables(ctx, m)
	if err != nil {
		return err
	}
	values, err := a.secretValues(vars)
	if err != nil {
		return err
	}
	maps.Copy(env, values)
	return nil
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
// processes, which cross into an enclosing slot.
func (a *App) explicitVariableNames(ctx context.Context, m model.Manifest) ([]string, error) {
	vars, err := a.resolveItemVariables(ctx, m)
	if err != nil {
		return nil, err
	}
	return vars.Names(), nil
}

// slotCheckoutEnvironment is what the checkout's own environment (its
// .envrc) sets for a process in a slot that encloses its processes, where
// it is loaded: the host never evaluates such a checkout's files, and the
// result is for the slot only, its PATH among it. What wi was configured to
// set is not in it, so it wins. A slot on the host has none: its plugins
// ran on the host.
func (a *App) slotCheckoutEnvironment(ctx context.Context, m model.Manifest, slot workspacecore.Slot) (map[string]string, error) {
	claim := m.Checkout.Claim
	if claim == nil || !workspacecore.Enclosing(*claim) {
		return nil, nil
	}
	vars, err := a.resolveItemVariables(ctx, m)
	if err != nil {
		return nil, err
	}
	given := maps.Clone(vars.Values)
	given["WI_ID"], given["WI_WORKTREE"] = m.ID, slot.Path()
	subject := plugin.Subject{ItemID: m.ID, RepositoryID: m.Repository.ID, ClaimID: claim.ID, Generation: claim.Generation}
	values, _, _, err := a.Preparation.Environment(ctx, "runtime", plugin.EnvironmentRequest{Subject: subject, Values: given, Exec: slot.Exec})
	if err != nil {
		return nil, err
	}
	for key := range given {
		delete(values, key)
	}
	for key := range vars.Secrets {
		delete(values, key)
	}
	return values, nil
}

// checkoutEnvironmentWarning says that a process runs without its
// checkout's environment. It does not keep the process from running: a slot
// often lacks what an .envrc written for the host uses.
func checkoutEnvironmentWarning(err error) string {
	return "running without the checkout's own environment: " + err.Error()
}

// recordEnvironmentDelivery records, on an item that holds an environment,
// that an agent start delivers it: the environment, its revision, who chose
// it and the names of the secret variables it sets, never their values.
func (a *App) recordEnvironmentDelivery(ctx context.Context, m model.Manifest) []string {
	if m.Environment == "" || a.Store == nil {
		return nil
	}
	vars, err := a.resolveItemVariables(ctx, m)
	if err != nil || vars.Environment == nil {
		return nil
	}
	var secretNames []string
	for key, source := range vars.Sources {
		if source == "environment "+m.Environment {
			secretNames = append(secretNames, key)
		}
	}
	slices.Sort(secretNames)
	data := map[string]any{"environment": m.Environment, "revision": vars.Environment.Revision, "chosen_by": m.EnvironmentChosenBy, "secrets": secretNames}
	if err := a.Store.AppendEvent(ctx, m.ID, model.NewEventFrom(ctx, a.now(), "environment.delivered", data)); err != nil {
		return []string{"could not record the environment's delivery: " + err.Error()}
	}
	return nil
}
