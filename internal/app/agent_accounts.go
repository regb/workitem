package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/regb/workitem/internal/agentdriver"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/secrets"
)

// agentLogin is how an item's agent is proven to its provider on the
// item's placement, as its profile's account says: the secrets to give it
// by variable, and plain variables, such as the account's configuration
// directory on the host. A profile without an account has none.
type agentLogin struct {
	Account    string
	Placement  string
	Credential model.AccountCredential
	// Secrets maps environment variables to stored secrets' names.
	Secrets map[string]string
	// Variables are set as they are, in the driver's environment.
	Variables map[string]string
	// Managed says wi prepares the configuration directory in Variables.
	Managed bool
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

// agentLogin resolves the item's profile's account on the item's placement:
// which credential proves it there and what the agent is given for it. It
// fails with a precondition naming what to run when the account or its
// credential on the placement is missing.
func (a *App) agentLogin(ctx context.Context, m model.Manifest) (*agentLogin, error) {
	profile, id := a.itemAccount(m)
	if id == "" {
		return nil, nil
	}
	support, ok := agentdriver.Accounts(profile.Driver)
	if !ok {
		return nil, apperr.Preconditionf("agent profile %s names account %s, and its driver %s does not support accounts", profile.Name, id, profile.Driver)
	}
	provider, name, err := model.ParseAccountID(id)
	if err != nil {
		return nil, apperr.Preconditionf("agent profile %s: %v", profile.Name, err)
	}
	if provider != support.Provider {
		return nil, apperr.Preconditionf("agent profile %s names account %s, and its driver %s uses %s accounts", profile.Name, id, profile.Driver, support.Provider)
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
	login := &agentLogin{Account: id, Placement: placement, Credential: credential, Secrets: map[string]string{}, Variables: map[string]string{}}
	switch credential.Kind {
	case model.CredentialNative:
	case model.CredentialToken:
		login.Secrets[support.TokenVariable] = credential.Secret
		// On the host, a configuration directory of the account's own
		// keeps the agent off the user's login, settings and sessions.
		if !enclosed {
			dir := a.AccountConfigDir(provider, name)
			if dir == "" {
				return nil, fmt.Errorf("account %s: no state directory for its configuration", id)
			}
			login.Variables[support.ConfigDirVariable] = dir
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

// resolveAgentEnvironment is what the item's agent gets for its logins, for
// its driver's environment only: the values of the secrets its repository's
// variables, its placement and its account name, and its account's plain variables. It prepares the
// configuration directory wi keeps for the account.
func (a *App) resolveAgentEnvironment(ctx context.Context, m model.Manifest) (secretValues, variables map[string]string, managed bool, err error) {
	login, err := a.agentLogin(ctx, m)
	if err != nil {
		return nil, nil, false, err
	}
	mapping := agentSecrets(m, login)
	if len(mapping) > 0 {
		if a.Secrets == nil {
			return nil, nil, false, apperr.Preconditionf("placement profile %s or its account names secrets, and this runtime has no secret store", m.PlacementProfileName())
		}
		secretValues, err = a.Secrets.Resolve(mapping)
		if err != nil {
			var missing *secrets.MissingError
			if login != nil && errors.As(err, &missing) && login.Secrets[missing.Variable] != "" {
				return nil, nil, false, apperr.Preconditionf("account %s's token on placement %s (secret %s) is not set: run wi account login %s --place %s", login.Account, login.Placement, missing.Secret, login.Account, login.Placement)
			}
			return nil, nil, false, fmt.Errorf("placement profile %s: %w", m.PlacementProfileName(), err)
		}
	}
	// The repository's variables that refer to secrets apply under the
	// placement's and the account's, as its plain variables do.
	repositoryValues := map[string]string{}
	if err := a.applyRepositorySecrets(ctx, m, repositoryValues); err != nil {
		return nil, nil, false, err
	}
	if len(repositoryValues) > 0 {
		maps.Copy(repositoryValues, secretValues)
		secretValues = repositoryValues
	}
	if login == nil {
		return secretValues, nil, false, nil
	}
	if login.Credential.Kind == model.CredentialToken {
		for _, dir := range login.Variables {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, nil, false, fmt.Errorf("prepare account %s's configuration directory: %w", login.Account, err)
			}
		}
	}
	return secretValues, login.Variables, login.Managed, nil
}
