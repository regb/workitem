package daemonapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/accountlogin"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/secrets"
)

// Accounts are a person's: which subscriptions pay for agents. Their
// credentials reach agents' environments, so changing them is the
// installation admin's, as secrets are. No response carries a value.

func (s *Server) requireAccountAdmin(ctx context.Context) error {
	if !s.installationAdmin(caller(ctx).principal) {
		return connect.NewError(connect.CodePermissionDenied, errors.New("changing accounts is the installation admin's"))
	}
	return nil
}

var credentialKinds = map[string]v1.AccountCredentialKind{
	model.CredentialNative:    v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_NATIVE,
	model.CredentialToken:     v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_TOKEN,
	model.CredentialConfigDir: v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_CONFIG_DIR,
	model.CredentialLogin:     v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_LOGIN,
}

// accountAPI is an account as the API says it: its credentials by name and
// kind, whether each one's secret is set, and the profiles that use it.
func (s *Server) accountAPI(account model.Account, profiles model.AgentProfiles, now time.Time) *v1.Account {
	out := &v1.Account{Name: account.ID(), Provider: account.Provider, Label: account.Label, CreatedAt: stamp(account.CreatedAt), Credentials: []*v1.AccountCredential{}, Profiles: []string{}}
	for _, c := range account.Credentials {
		row := &v1.AccountCredential{Placement: c.Placement, Kind: credentialKinds[c.Kind], Secret: c.Secret, OwnedSecret: c.Owned, ConfigDir: c.ConfigDir, SetAt: stamp(c.SetAt)}
		if c.Kind == model.CredentialToken && s.App != nil && s.App.Secrets != nil {
			if info, err := s.App.Secrets.Info(c.Secret); err == nil {
				row.SecretSet = true
				row.Old = !info.SetAt.IsZero() && info.Old(now)
			}
		}
		if c.Kind == model.CredentialLogin && s.App != nil {
			row.LoginDir = s.App.AccountLoginDir(c.Placement, account.Provider, account.Name)
			if support, ok := agentdriver.AccountProvider(account.Provider); ok && row.LoginDir != "" {
				row.LoginSet = accountlogin.Present(row.LoginDir, support)
			}
		}
		out.Credentials = append(out.Credentials, row)
	}
	for _, p := range profiles.Profiles {
		if p.Account == account.ID() {
			out.Profiles = append(out.Profiles, p.Name)
		}
	}
	return out
}

func (s *Server) ListAccounts(ctx context.Context, req *connect.Request[v1.ListAccountsRequest]) (*connect.Response[v1.ListAccountsResponse], error) {
	accounts, err := s.Local.Accounts(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	profiles, err := s.Local.AgentProfiles(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	now := time.Now()
	out := &v1.ListAccountsResponse{Accounts: []*v1.Account{}, Revision: uint32(accounts.Revision)}
	for _, account := range accounts.Accounts {
		out.Accounts = append(out.Accounts, s.accountAPI(account, profiles, now))
	}
	slices.SortFunc(out.Accounts, func(a, b *v1.Account) int { return strings.Compare(a.Name, b.Name) })
	return connect.NewResponse(out), nil
}

// changeAccount applies a change as the caller and returns the account it
// names, as it now is.
func (s *Server) changeAccount(ctx context.Context, id string, command coordinator.ChangeAccountCommand) (*v1.Account, error) {
	command.Actor = caller(ctx).principal.String()
	accounts, err := s.Local.ChangeAccount(ctx, command)
	if err != nil {
		return nil, rpcError(err)
	}
	account, ok := accounts.Find(id)
	if !ok {
		return nil, nil
	}
	profiles, err := s.Local.AgentProfiles(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	return s.accountAPI(account, profiles, time.Now()), nil
}

// parseAccount checks an account's name and that some driver supports its
// provider.
func parseAccount(id string) (string, string, error) {
	provider, name, err := model.ParseAccountID(id)
	if err != nil {
		return "", "", invalid(err.Error())
	}
	if _, ok := agentdriver.AccountProvider(provider); !ok {
		return "", "", invalid(fmt.Sprintf("no agent driver supports %s accounts", provider))
	}
	return provider, name, nil
}

func (s *Server) PutAccount(ctx context.Context, req *connect.Request[v1.PutAccountRequest]) (*connect.Response[v1.PutAccountResponse], error) {
	if err := s.requireAccountAdmin(ctx); err != nil {
		return nil, err
	}
	provider, name, err := parseAccount(req.Msg.Account)
	if err != nil {
		return nil, err
	}
	account := model.Account{Provider: provider, Name: name, Label: req.Msg.Label, CreatedAt: time.Now().UTC()}
	if err := account.Validate(); err != nil {
		return nil, invalid(err.Error())
	}
	out, err := s.changeAccount(ctx, account.ID(), coordinator.ChangeAccountCommand{Put: &account})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.PutAccountResponse{Account: out}), nil
}

func (s *Server) DeleteAccount(ctx context.Context, req *connect.Request[v1.DeleteAccountRequest]) (*connect.Response[v1.DeleteAccountResponse], error) {
	if err := s.requireAccountAdmin(ctx); err != nil {
		return nil, err
	}
	accounts, err := s.Local.Accounts(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	account, ok := accounts.Find(req.Msg.Account)
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no account %s", req.Msg.Account))
	}
	profiles, err := s.Local.AgentProfiles(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	users := []string{}
	for _, p := range profiles.Profiles {
		if p.Account == account.ID() {
			users = append(users, p.Name)
		}
	}
	if len(users) > 0 {
		return nil, precondition(fmt.Sprintf("account %s is used by agent profiles %s: change them first", account.ID(), strings.Join(users, ", ")))
	}
	revision := accounts.Revision
	if _, err := s.Local.ChangeAccount(ctx, coordinator.ChangeAccountCommand{ExpectedRevision: &revision, Remove: account.ID(), Actor: caller(ctx).principal.String()}); err != nil {
		return nil, rpcError(err)
	}
	for _, c := range account.Credentials {
		s.removeOwnedSecret(c)
		s.removeLogin(account, c)
	}
	return connect.NewResponse(&v1.DeleteAccountResponse{}), nil
}

// removeOwnedSecret deletes a credential's secret when it was stored
// through the account. A failure leaves a secret wi secret delete removes.
func (s *Server) removeOwnedSecret(c model.AccountCredential) {
	if !c.Owned || c.Secret == "" || s.App == nil || s.App.Secrets == nil {
		return
	}
	if err := s.App.Secrets.Delete(c.Secret); err != nil && !errors.Is(err, apperr.NotFound) {
		fmt.Fprintf(os.Stderr, "wi: delete secret %s: %v\n", c.Secret, err)
	}
}

// removeLogin deletes a login credential's directory, which wi keeps. A
// failure leaves a directory a later login replaces.
func (s *Server) removeLogin(account model.Account, c model.AccountCredential) {
	if c.Kind != model.CredentialLogin || s.App == nil {
		return
	}
	if dir := s.App.AccountLoginDir(c.Placement, account.Provider, account.Name); dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(os.Stderr, "wi: remove account %s's login on placement %s: %v\n", account.ID(), c.Placement, err)
		}
	}
}

func (s *Server) SetAccountCredential(ctx context.Context, req *connect.Request[v1.SetAccountCredentialRequest]) (*connect.Response[v1.SetAccountCredentialResponse], error) {
	if err := s.requireAccountAdmin(ctx); err != nil {
		return nil, err
	}
	provider, name, err := parseAccount(req.Msg.Account)
	if err != nil {
		return nil, err
	}
	support, _ := agentdriver.AccountProvider(provider)
	if !model.ValidPlacementProfileName(req.Msg.Placement) {
		return nil, invalid(fmt.Sprintf("invalid placement profile name %q", req.Msg.Placement))
	}
	placements, err := s.Local.PlacementProfiles(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	placement, known := placements.Find(req.Msg.Placement)
	if !known {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no placement profile %s", req.Msg.Placement))
	}
	accounts, err := s.Local.Accounts(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	account, ok := accounts.Find(req.Msg.Account)
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no account %s: add it with wi account add %s", req.Msg.Account, req.Msg.Account))
	}
	previous, hadPrevious := account.Credential(placement.Name)
	credential := model.AccountCredential{Placement: placement.Name, SetAt: time.Now().UTC()}
	switch value := req.Msg.Credential.(type) {
	case *v1.SetAccountCredentialRequest_Native:
		if !value.Native {
			return nil, invalid("native must be true")
		}
		credential.Kind = model.CredentialNative
	case *v1.SetAccountCredentialRequest_ConfigDir:
		if placement.Isolation != "" && placement.Isolation != "none" {
			return nil, invalid(fmt.Sprintf("placement %s encloses its agents (isolation %s): a host configuration directory is for placements without isolation; give it a token", placement.Name, placement.Isolation))
		}
		credential.Kind, credential.ConfigDir = model.CredentialConfigDir, value.ConfigDir
		if info, err := os.Stat(value.ConfigDir); err != nil || !info.IsDir() {
			return nil, invalid(fmt.Sprintf("configuration directory %s is not a directory on the daemon's host", value.ConfigDir))
		}
	case *v1.SetAccountCredentialRequest_Secret:
		if s.App == nil || s.App.Secrets == nil {
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("the secret store is not configured"))
		}
		if err := secrets.ValidName(value.Secret); err != nil {
			return nil, rpcError(err)
		}
		if _, err := s.App.Secrets.Info(value.Secret); err != nil {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("secret %s is not set: set it with wi secret set %s", value.Secret, value.Secret))
		}
		credential.Kind, credential.Secret = model.CredentialToken, value.Secret
	case *v1.SetAccountCredentialRequest_Token:
		if s.App == nil || s.App.Secrets == nil {
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("the secret store is not configured"))
		}
		secret := model.AccountSecretName(provider, name, placement.Name)
		if hadPrevious && previous.Kind == model.CredentialToken && !previous.Owned && previous.Secret == secret {
			return nil, precondition(fmt.Sprintf("secret %s is bound to the account and not its own; delete the credential first", secret))
		}
		if _, err := s.App.Secrets.Set(secret, value.Token); err != nil {
			return nil, rpcError(err)
		}
		credential.Kind, credential.Secret, credential.Owned = model.CredentialToken, secret, true
	case *v1.SetAccountCredentialRequest_Login:
		enclosed := placement.Isolation != "" && placement.Isolation != "none"
		if !enclosed && !support.HostLogin && support.Accepts(model.CredentialLogin) {
			return nil, invalid(fmt.Sprintf("%s logins are for placements that enclose their agents; on placement %s, use --native", provider, placement.Name))
		}
		credential.Kind = model.CredentialLogin
	default:
		return nil, invalid("a credential is a token, a secret, a configuration directory, a login, or native")
	}
	if !support.Accepts(credential.Kind) {
		return nil, invalid(fmt.Sprintf("%s accounts take %s credentials, not %s", provider, strings.Join(support.Kinds, ", "), credential.Kind))
	}
	if login := req.Msg.GetLogin(); len(login.GetContent()) > 0 {
		if s.App == nil {
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("the daemon keeps no login directories"))
		}
		dir := s.App.AccountLoginDir(placement.Name, provider, name)
		if dir == "" {
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("the daemon has no state directory for logins"))
		}
		if err := accountlogin.Write(dir, support, login.Content); err != nil {
			return nil, rpcError(err)
		}
	}
	revision := accounts.Revision
	out, err := s.changeAccount(ctx, account.ID(), coordinator.ChangeAccountCommand{ExpectedRevision: &revision, Account: account.ID(), SetCredential: &credential})
	if err != nil {
		return nil, err
	}
	// A replaced credential's own secret goes, unless the new one reuses it;
	// so does a login directory a credential of another kind replaces.
	if hadPrevious && previous.Secret != credential.Secret {
		s.removeOwnedSecret(previous)
	}
	if hadPrevious && credential.Kind != model.CredentialLogin {
		s.removeLogin(account, previous)
	}
	return connect.NewResponse(&v1.SetAccountCredentialResponse{Account: out}), nil
}

func (s *Server) DeleteAccountCredential(ctx context.Context, req *connect.Request[v1.DeleteAccountCredentialRequest]) (*connect.Response[v1.DeleteAccountCredentialResponse], error) {
	if err := s.requireAccountAdmin(ctx); err != nil {
		return nil, err
	}
	accounts, err := s.Local.Accounts(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	account, ok := accounts.Find(req.Msg.Account)
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no account %s", req.Msg.Account))
	}
	previous, ok := account.Credential(req.Msg.Placement)
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("account %s has no credential on placement %s", account.ID(), req.Msg.Placement))
	}
	revision := accounts.Revision
	out, err := s.changeAccount(ctx, account.ID(), coordinator.ChangeAccountCommand{ExpectedRevision: &revision, Account: account.ID(), RemoveCredential: req.Msg.Placement})
	if err != nil {
		return nil, err
	}
	s.removeOwnedSecret(previous)
	s.removeLogin(account, previous)
	return connect.NewResponse(&v1.DeleteAccountCredentialResponse{Account: out}), nil
}

// checkProfileAccount checks an agent profile's account: it exists, and
// its provider is the one the profile's driver supports.
func (s *Server) checkProfileAccount(ctx context.Context, p model.AgentProfile) error {
	if p.Account == "" {
		return nil
	}
	provider, _, err := model.ParseAccountID(p.Account)
	if err != nil {
		return invalid(err.Error())
	}
	providers := agentdriver.DriverProviders(p.Driver)
	if len(providers) == 0 {
		return invalid(fmt.Sprintf("driver %s does not support accounts yet", p.Driver))
	}
	if support, ok := agentdriver.AccountProvider(provider); !ok || support.Driver != p.Driver {
		return invalid(fmt.Sprintf("driver %s uses accounts of %s, not %s", p.Driver, strings.Join(providers, ", "), p.Account))
	}
	accounts, err := s.Local.Accounts(ctx)
	if err != nil {
		return rpcError(err)
	}
	if _, ok := accounts.Find(p.Account); !ok {
		return connect.NewError(connect.CodeNotFound, fmt.Errorf("no account %s: add it with wi account add %s", p.Account, p.Account))
	}
	return nil
}
