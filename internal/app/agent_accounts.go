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

	"github.com/regb/workitem/internal/accountlogin"
	"github.com/regb/workitem/internal/agentdriver"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/secrets"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// agentLogin is how an item's agent is proven to its provider on the
// item's placement, as its profile's account says: the secrets to give it
// by variable, plain variables, such as the account's configuration
// directory on the host, and what its driver's launch environment names,
// such as a login file. A profile without an account has none.
type agentLogin struct {
	Account    string
	Placement  string
	Support    agentdriver.AccountSupport
	Credential model.AccountCredential
	// Secrets maps environment variables to stored secrets' names.
	Secrets map[string]string
	// Variables are set as they are, in the driver's environment.
	Variables map[string]string
	// Launch is added to the driver's launch environment.
	Launch map[string]string
	// Managed says wi prepares the configuration directory in Variables.
	Managed bool
	// LoginDir is a login credential's directory on the daemon's host,
	// which an enclosed agent is granted or its slot mounts.
	LoginDir string
}

// accounts reads the daemon's accounts.
func (a *App) accounts(ctx context.Context) (model.Accounts, error) {
	if a.LoadAccounts == nil {
		return a.StaticAccounts, nil
	}
	return a.LoadAccounts(ctx)
}

// itemAccount names the account the item's agent profile uses, if any.
func (a *App) itemAccount(m model.Manifest) (model.AgentProfile, string) {
	profile, ok := a.Agents()[a.agentProfileName(m.Agent)]
	if !ok {
		return profile, ""
	}
	return profile, profile.Account
}

// ItemAccount names the account the item's agent profile uses, if any.
func (a *App) ItemAccount(m model.Manifest) string {
	_, account := a.itemAccount(m)
	return account
}

// accountDriverDir is the part of an account's directory that is a
// driver's own: its name when several drivers use the account, whose
// configurations differ (Codex's home and Pi's agent directory), and none
// when one driver does, so that an account's directory stays where it was.
func accountDriverDir(provider, driver string) string {
	if driver == "" || !agentdriver.SharedProvider(provider) {
		return ""
	}
	return driver
}

// AccountConfigDir is the configuration directory wi keeps for an account
// whose token or login runs a driver's agents on the host, so that they
// never use the user's own configuration.
func (a *App) AccountConfigDir(provider, name, driver string) string {
	if a.AgentRuntimeStateRoot == "" {
		return ""
	}
	return filepath.Join(a.AgentRuntimeStateRoot, "accounts", provider, name, accountDriverDir(provider, driver))
}

// AccountLoginRoot is the directory a placement profile's login
// credentials are kept under, one directory per account.
func (a *App) AccountLoginRoot(placement string) string {
	if a.AgentRuntimeStateRoot == "" || !model.ValidPlacementProfileName(placement) {
		return ""
	}
	return filepath.Join(a.AgentRuntimeStateRoot, "logins", placement)
}

// AccountLoginDir is the directory of an account's login credential on a
// placement profile for a driver.
func (a *App) AccountLoginDir(placement, provider, name, driver string) string {
	root := a.AccountLoginRoot(placement)
	if root == "" {
		return ""
	}
	return filepath.Join(root, provider, name, accountDriverDir(provider, driver))
}

// SlotLoginMounts are the directories an item's relayed slot mounts for
// its agent's logins: its account's login directory on the item's
// placement, which the account's agents in every slot of the placement
// share, and no other account's. A profile without an account, or an
// account whose credential on the placement is no login, mounts nothing.
// A slot made before its account's login, or for another account, cannot
// reach it: its driver says to release the workspace and start again.
func (a *App) SlotLoginMounts(ctx context.Context, m model.Manifest) ([]slotprotocol.Mount, error) {
	profile, id := a.itemAccount(m)
	if id == "" {
		return nil, nil
	}
	provider, name, err := model.ParseAccountID(id)
	if err != nil {
		return nil, nil
	}
	if support, ok := agentdriver.AccountSupportFor(profile.Driver, provider); !ok || !support.Accepts(model.CredentialLogin) {
		return nil, nil
	}
	accounts, err := a.accounts(ctx)
	if err != nil {
		return nil, fmt.Errorf("read accounts: %w", err)
	}
	account, ok := accounts.Find(id)
	if !ok {
		return nil, nil
	}
	placement := m.PlacementProfileName()
	credential, ok := account.CredentialFor(placement, profile.Driver)
	if !ok || credential.Kind != model.CredentialLogin {
		return nil, nil
	}
	dir := a.AccountLoginDir(placement, provider, name, profile.Driver)
	if dir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("prepare account %s's login directory: %w", id, err)
	}
	return []slotprotocol.Mount{{Path: dir}}, nil
}

// agentLogin resolves the item's profile's account on the item's placement:
// which credential proves it there and what the agent is given for it. It
// fails with a precondition naming what to run when the account or its
// credential on the placement is missing.
func (a *App) agentLogin(ctx context.Context, m model.Manifest) (*agentLogin, error) {
	profile, id := a.itemAccount(m)
	if id == "" {
		return nil, nil
	}
	provider, name, err := model.ParseAccountID(id)
	if err != nil {
		return nil, apperr.Preconditionf("agent profile %s: %v", profile.Name, err)
	}
	support, ok := agentdriver.AccountSupportFor(profile.Driver, provider)
	if !ok {
		if providers := agentdriver.DriverProviders(profile.Driver); len(providers) > 0 {
			return nil, apperr.Preconditionf("agent profile %s names account %s, and its driver %s uses accounts of %s", profile.Name, id, profile.Driver, strings.Join(providers, ", "))
		}
		return nil, apperr.Preconditionf("agent profile %s names account %s, and its driver %s does not support accounts", profile.Name, id, profile.Driver)
	}
	accounts, err := a.accounts(ctx)
	if err != nil {
		return nil, fmt.Errorf("read accounts: %w", err)
	}
	account, ok := accounts.Find(id)
	if !ok {
		return nil, apperr.Preconditionf("agent profile %s names account %s, which does not exist: add it with wi account add %s", profile.Name, id, id)
	}
	placement := m.PlacementProfileName()
	credential, ok := account.CredentialFor(placement, profile.Driver)
	if !ok {
		return nil, noCredential(account, placement, provider, profile.Driver)
	}
	enclosed := m.Checkout.Claim != nil && workspacecore.Enclosing(*m.Checkout.Claim)
	login := &agentLogin{Account: id, Placement: placement, Support: support, Credential: credential, Secrets: map[string]string{}, Variables: map[string]string{}, Launch: map[string]string{}}
	if !support.Accepts(credential.Kind) {
		return nil, apperr.Preconditionf("account %s's credential on placement %s is a %s, which %s accounts do not take: run wi account login %s --place %s", id, placement, credential.Kind, provider, id, placement)
	}
	switch credential.Kind {
	case model.CredentialNative:
	case model.CredentialToken:
		login.Secrets[support.TokenVariable] = credential.Secret
		// On the host, a configuration directory of the account's own
		// keeps the agent off the user's login, settings and sessions.
		if !enclosed && support.ConfigDirVariable != "" {
			dir := a.AccountConfigDir(provider, name, profile.Driver)
			if dir == "" {
				return nil, fmt.Errorf("account %s: no state directory for its configuration", id)
			}
			login.Variables[support.ConfigDirVariable] = dir
			login.Managed = true
		}
	case model.CredentialLogin:
		if !enclosed && !support.HostLogin {
			return nil, apperr.Preconditionf("account %s's login on placement %s is for enclosed placements: %s keeps a host login of the user's own", id, placement, profile.Driver)
		}
		dir := a.AccountLoginDir(placement, provider, name, profile.Driver)
		if dir == "" {
			return nil, fmt.Errorf("account %s: no state directory for its login", id)
		}
		login.LoginDir = dir
		login.Launch[agentdriver.AccountLoginVariable] = filepath.Join(dir, support.LoginFile)
		// On the host, the driver's configuration directory is the
		// account's own, which the driver links the login file into.
		if !enclosed && support.ConfigDirVariable != "" {
			config := a.AccountConfigDir(provider, name, profile.Driver)
			if config == "" {
				return nil, fmt.Errorf("account %s: no state directory for its configuration", id)
			}
			login.Variables[support.ConfigDirVariable] = config
			login.Managed = true
		}
	case model.CredentialConfigDir:
		if enclosed {
			return nil, apperr.Preconditionf("account %s's credential on placement %s is a host configuration directory, and the placement encloses its agents: run wi account login %s --place %s with a token", id, placement, id, placement)
		}
		login.Variables[support.ConfigDirVariable] = credential.ConfigDir
		login.Managed = true
	default:
		return nil, apperr.Preconditionf("account %s has a credential of unknown kind %q on placement %s", id, credential.Kind, placement)
	}
	return login, nil
}

// noCredential refuses an agent whose account is not proven on its
// placement. An account proven elsewhere usually means the wrong machine was
// chosen, so those come first.
func noCredential(account model.Account, placement, provider, driver string) error {
	var others []string
	for _, credential := range account.Credentials {
		if _, ok := account.CredentialFor(credential.Placement, driver); ok && !slices.Contains(others, credential.Placement) {
			others = append(others, credential.Placement)
		}
	}
	login := fmt.Sprintf("run wi account login %s --place %s%s", account.ID(), placement, driverFlag(provider, driver))
	if len(others) > 0 {
		return apperr.Preconditionf("account %s has no login on placement %s, only on %s: place the item there, or %s", account.ID(), placement, strings.Join(others, ", "), login)
	}
	return apperr.Preconditionf("account %s has no credential on placement %s for %s: %s", account.ID(), placement, driver, login)
}

// CheckAccountPlacement refuses, before an item first claims a workspace,
// an account with no credential on the item's placement. The claim would fix
// the item to a machine its agent cannot start on.
func (a *App) CheckAccountPlacement(ctx context.Context, opts ResolveOptions) error {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil || m.Checkout.EverMaterialized() {
		return err
	}
	return a.checkAccountOn(ctx, m, m.PlacementProfileName())
}

// CheckAccountOn refuses moving an item to a placement its agent's account
// has no credential on.
func (a *App) CheckAccountOn(ctx context.Context, opts ResolveOptions, placement string) error {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil {
		return err
	}
	return a.checkAccountOn(ctx, m, placement)
}

func (a *App) checkAccountOn(ctx context.Context, m model.Manifest, placement string) error {
	profile, id := a.itemAccount(m)
	if id == "" {
		return nil
	}
	provider, _, err := model.ParseAccountID(id)
	if err != nil {
		return nil
	}
	accounts, err := a.accounts(ctx)
	if err != nil {
		return fmt.Errorf("read accounts: %w", err)
	}
	// A missing or unsuitable account is refused as the agent starts.
	account, ok := accounts.Find(id)
	if !ok {
		return nil
	}
	if _, ok := account.CredentialFor(placement, profile.Driver); !ok {
		return noCredential(account, placement, provider, profile.Driver)
	}
	return nil
}

// driverFlag is the --driver a wi account login command for a driver
// needs: none when the account's provider has one driver.
func driverFlag(provider, driver string) string {
	if !agentdriver.SharedProvider(provider) {
		return ""
	}
	return " --driver " + driver
}

// checkAgentLogins confirms, before an agent starts, that its account has a
// credential on the item's placement and that every secret the placement
// and the account name is set.
func (a *App) checkAgentLogins(ctx context.Context, m model.Manifest) error {
	login, err := a.agentLogin(ctx, m)
	if err != nil {
		return err
	}
	if err := a.checkItemEnvironment(ctx, m); err != nil {
		return err
	}
	if login != nil && login.LoginDir != "" {
		if !accountlogin.Present(login.LoginDir, login.Support) {
			provider, _, _ := model.ParseAccountID(login.Account)
			return apperr.Preconditionf("account %s has no login on placement %s yet: run wi account login %s --place %s%s --login", login.Account, login.Placement, login.Account, login.Placement, driverFlag(provider, login.Support.Driver))
		}
	}
	if login == nil || len(login.Secrets) == 0 {
		return nil
	}
	if a.Secrets == nil {
		return apperr.Preconditionf("account %s uses a stored token, and this daemon has no secret store", login.Account)
	}
	if err := a.Secrets.Check(login.Secrets); err != nil {
		var missing *secrets.MissingError
		if errors.As(err, &missing) {
			return apperr.Preconditionf("account %s's token on placement %s (secret %s) is not set: run wi account login %s --place %s", login.Account, login.Placement, missing.Secret, login.Account, login.Placement)
		}
		return fmt.Errorf("account %s: %w", login.Account, err)
	}
	return nil
}

// CheckAgentLogins confirms, before an agent is started, that its account
// and placement give it what they name.
func (a *App) CheckAgentLogins(ctx context.Context, opts ResolveOptions) error {
	m, err := a.ResolveItem(ctx, opts)
	if err != nil {
		return err
	}
	return a.checkAgentLogins(ctx, m)
}

// agentEnvironment is what an item's agent gets for its logins.
type agentEnvironment struct {
	// Secrets are the values of the secrets its placement and account name,
	// by variable.
	Secrets map[string]string
	// Variables are its account's plain variables, such as a configuration
	// directory on the host.
	Variables map[string]string
	// Launch is added to its driver's launch environment, such as the path
	// of its login file.
	Launch map[string]string
	// Managed says wi prepares the configuration directory in Variables.
	Managed bool
	// LoginDir is its login credential's directory, which an enclosed
	// agent is granted.
	LoginDir string
}

// resolveAgentEnvironment is what the item's agent gets for its logins, for
// its driver's environment only: the values of the secrets its repository's
// variables, its placement and its account name, and its account's plain
// variables and launch variables. It prepares the configuration directory
// wi keeps for the account.
func (a *App) resolveAgentEnvironment(ctx context.Context, m model.Manifest) (agentEnvironment, error) {
	login, err := a.agentLogin(ctx, m)
	if err != nil {
		return agentEnvironment{}, err
	}
	out := agentEnvironment{}
	// The item's variables that name secrets: its placement's, its
	// repository's and its environment's, decided per key with the plain ones.
	vars, err := a.resolveItemVariables(ctx, m)
	if err != nil {
		return agentEnvironment{}, err
	}
	if out.Secrets, err = a.secretValues(vars); err != nil {
		return agentEnvironment{}, err
	}
	// The account's token applies over them all.
	if login != nil && len(login.Secrets) > 0 {
		if a.Secrets == nil {
			return agentEnvironment{}, apperr.Preconditionf("account %s uses a stored token, and this runtime has no secret store", login.Account)
		}
		token, err := a.Secrets.Resolve(login.Secrets)
		if err != nil {
			var missing *secrets.MissingError
			if errors.As(err, &missing) {
				return agentEnvironment{}, apperr.Preconditionf("account %s's token on placement %s (secret %s) is not set: run wi account login %s --place %s", login.Account, login.Placement, missing.Secret, login.Account, login.Placement)
			}
			return agentEnvironment{}, fmt.Errorf("account %s: %w", login.Account, err)
		}
		maps.Copy(out.Secrets, token)
	}
	if login == nil {
		return out, nil
	}
	if login.Credential.Kind == model.CredentialToken || login.Credential.Kind == model.CredentialLogin {
		for _, dir := range login.Variables {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return agentEnvironment{}, fmt.Errorf("prepare account %s's configuration directory: %w", login.Account, err)
			}
		}
	}
	out.Variables, out.Launch, out.Managed, out.LoginDir = login.Variables, login.Launch, login.Managed, login.LoginDir
	return out, nil
}
