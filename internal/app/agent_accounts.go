package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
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

// AccountConfigDir is the configuration directory wi keeps for an account
// whose token runs agents on the host, so that they never use the user's
// own configuration.
func (a *App) AccountConfigDir(provider, name string) string {
	if a.AgentRuntimeStateRoot == "" {
		return ""
	}
	return filepath.Join(a.AgentRuntimeStateRoot, "accounts", provider, name)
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
// placement profile.
func (a *App) AccountLoginDir(placement, provider, name string) string {
	root := a.AccountLoginRoot(placement)
	if root == "" {
		return ""
	}
	return filepath.Join(root, provider, name)
}

// SlotLoginMounts are the directories an item's relayed slot mounts for
// its agent's logins: its account's login directory on the item's
// placement, which the account's agents in every slot of the placement
// share, and no other account's. A profile without an account, or an
// account whose credential on the placement is no login, mounts nothing.
// A slot made before its account's login, or for another account, cannot
// reach it: its driver says to release the workspace and start again.
func (a *App) SlotLoginMounts(ctx context.Context, m model.Manifest) ([]slotprotocol.Mount, error) {
	_, id := a.itemAccount(m)
	if id == "" {
		return nil, nil
	}
	provider, name, err := model.ParseAccountID(id)
	if err != nil {
		return nil, nil
	}
	if support, ok := agentdriver.AccountProvider(provider); !ok || !support.Accepts(model.CredentialLogin) {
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
	if credential, ok := account.Credential(placement); !ok || credential.Kind != model.CredentialLogin {
		return nil, nil
	}
	dir := a.AccountLoginDir(placement, provider, name)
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
	support, ok := agentdriver.AccountProvider(provider)
	if !ok || support.Driver != profile.Driver {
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
	credential, ok := account.Credential(placement)
	if !ok {
		return nil, apperr.Preconditionf("account %s has no credential on placement %s: run wi account login %s --place %s", id, placement, id, placement)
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
			dir := a.AccountConfigDir(provider, name)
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
		dir := a.AccountLoginDir(placement, provider, name)
		if dir == "" {
			return nil, fmt.Errorf("account %s: no state directory for its login", id)
		}
		login.LoginDir = dir
		login.Launch[agentdriver.AccountLoginVariable] = filepath.Join(dir, support.LoginFile)
		// On the host, the driver's configuration directory is the
		// account's own, which the driver links the login file into.
		if !enclosed && support.ConfigDirVariable != "" {
			config := a.AccountConfigDir(provider, name)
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

// agentSecrets is the item's mapping of environment variables to stored
// secrets: its placement's, with its account's token over them.
func agentSecrets(m model.Manifest, login *agentLogin) map[string]string {
	mapping := maps.Clone(placementSecrets(m))
	if login != nil && len(login.Secrets) > 0 {
		if mapping == nil {
			mapping = map[string]string{}
		}
		maps.Copy(mapping, login.Secrets)
	}
	return mapping
}

// checkAgentLogins confirms, before an agent starts, that its account has a
// credential on the item's placement and that every secret the placement
// and the account name is set.
func (a *App) checkAgentLogins(ctx context.Context, m model.Manifest) error {
	login, err := a.agentLogin(ctx, m)
	if err != nil {
		return err
	}
	if err := a.checkRepositorySecrets(ctx, m); err != nil {
		return err
	}
	if err := a.checkPlacementSecrets(m); err != nil {
		return err
	}
	if login != nil && login.LoginDir != "" {
		if !accountlogin.Present(login.LoginDir, login.Support) {
			return apperr.Preconditionf("account %s has no login on placement %s yet: run wi account login %s --place %s --login", login.Account, login.Placement, login.Account, login.Placement)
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
	mapping := agentSecrets(m, login)
	if len(mapping) > 0 {
		if a.Secrets == nil {
			return agentEnvironment{}, apperr.Preconditionf("placement profile %s or its account names secrets, and this runtime has no secret store", m.PlacementProfileName())
		}
		out.Secrets, err = a.Secrets.Resolve(mapping)
		if err != nil {
			var missing *secrets.MissingError
			if login != nil && errors.As(err, &missing) && login.Secrets[missing.Variable] != "" {
				return agentEnvironment{}, apperr.Preconditionf("account %s's token on placement %s (secret %s) is not set: run wi account login %s --place %s", login.Account, login.Placement, missing.Secret, login.Account, login.Placement)
			}
			return agentEnvironment{}, fmt.Errorf("placement profile %s: %w", m.PlacementProfileName(), err)
		}
	}
	// The repository's variables that refer to secrets apply under the
	// placement's and the account's, as its plain variables do.
	repositoryValues := map[string]string{}
	if err := a.applyRepositorySecrets(ctx, m, repositoryValues); err != nil {
		return agentEnvironment{}, err
	}
	if len(repositoryValues) > 0 {
		maps.Copy(repositoryValues, out.Secrets)
		out.Secrets = repositoryValues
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
