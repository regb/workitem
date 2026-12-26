package daemonapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/secrets"
)

// Secrets are values a person gives agents' logins. Every call is the
// installation admin's: a secret reaches the agents of every placement that
// names it. No response carries a value.

func (s *Server) secretStore(ctx context.Context) (*secrets.Store, error) {
	if !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("secrets are the installation admin's"))
	}
	if s.App == nil || s.App.Secrets == nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("the secret store is not configured"))
	}
	return s.App.Secrets, nil
}

func secretAPI(info secrets.Info, now time.Time) *v1.Secret {
	return &v1.Secret{Name: info.Name, SetAt: stamp(info.SetAt), Old: !info.SetAt.IsZero() && info.Old(now)}
}

func (s *Server) SetSecret(ctx context.Context, req *connect.Request[v1.SetSecretRequest]) (*connect.Response[v1.SetSecretResponse], error) {
	store, err := s.secretStore(ctx)
	if err != nil {
		return nil, err
	}
	info, err := store.Set(req.Msg.Name, req.Msg.Value)
	if err != nil {
		return nil, rpcError(err)
	}
	return response(&v1.SetSecretResponse{Secret: secretAPI(info, time.Now())}, nil)
}

func (s *Server) ListSecrets(ctx context.Context, req *connect.Request[v1.ListSecretsRequest]) (*connect.Response[v1.ListSecretsResponse], error) {
	store, err := s.secretStore(ctx)
	if err != nil {
		return nil, err
	}
	list, err := store.List()
	if err != nil {
		return nil, rpcError(err)
	}
	now := time.Now()
	out := &v1.ListSecretsResponse{Secrets: []*v1.Secret{}}
	for _, info := range list {
		out.Secrets = append(out.Secrets, secretAPI(info, now))
	}
	return response(out, nil)
}

func (s *Server) DeleteSecret(ctx context.Context, req *connect.Request[v1.DeleteSecretRequest]) (*connect.Response[v1.DeleteSecretResponse], error) {
	store, err := s.secretStore(ctx)
	if err != nil {
		return nil, err
	}
	if err := store.Delete(req.Msg.Name); err != nil {
		return nil, rpcError(err)
	}
	return response(&v1.DeleteSecretResponse{}, nil)
}

// secretDiagnostics reports, for a person, the secrets set more than about
// eleven months ago, and the secrets placement profiles name that are not
// set.
func (s *Server) secretDiagnostics(ctx context.Context) []*v1.Diagnostic {
	if caller(ctx).principal.item() || s.App == nil || s.App.Secrets == nil {
		return nil
	}
	list, err := s.App.Secrets.List()
	if err != nil {
		return []*v1.Diagnostic{{Check: "secrets", Ok: false, Detail: err.Error()}}
	}
	now := time.Now()
	problems := []string{}
	set := map[string]bool{}
	for _, info := range list {
		set[info.Name] = true
		if info.SetAt.IsZero() {
			problems = append(problems, fmt.Sprintf("secret %s is malformed; set it again", info.Name))
		} else if info.Old(now) {
			problems = append(problems, fmt.Sprintf("secret %s was set on %s, more than eleven months ago; a setup-token lasts a year: replace it", info.Name, info.SetAt.Format("2006-01-02")))
		}
	}
	if record, err := s.Local.PlacementProfiles(ctx); err == nil {
		for _, profile := range record.Profiles {
			for variable, secret := range profile.EnvironmentSecrets {
				if !set[secret] {
					problems = append(problems, fmt.Sprintf("placement profile %s maps %s to secret %s, which is not set", profile.Name, variable, secret))
				}
			}
		}
	}
	if record, err := s.Local.PlacementProfiles(ctx); err == nil {
		for _, profile := range record.Profiles {
			for setting, secret := range driverSecrets(profile) {
				if !set[secret] {
					problems = append(problems, fmt.Sprintf("placement profile %s gives its driver %s from secret %s, which is not set", profile.Name, setting, secret))
				}
			}
		}
	}
	if accounts, err := s.Local.Accounts(ctx); err == nil {
		for _, account := range accounts.Accounts {
			for _, c := range account.Credentials {
				if c.Kind == model.CredentialToken && !set[c.Secret] {
					problems = append(problems, fmt.Sprintf("account %s's token on placement %s (secret %s) is not set: run wi account login %s --place %s", account.ID(), c.Placement, c.Secret, account.ID(), c.Placement))
				}
			}
		}
	}
	if len(list) == 0 && len(problems) == 0 {
		return nil
	}
	detail := fmt.Sprintf("%d set", len(list))
	if len(problems) > 0 {
		detail = fmt.Sprintf("%s; %s", detail, strings.Join(problems, "; "))
	}
	return []*v1.Diagnostic{{Check: "secrets", Ok: len(problems) == 0, Detail: detail}}
}

// loginDiagnostics notes, for a person, the placement profiles that give an
// agent its login through environment_secrets: they work, and accounts are
// the intended route (wi account login), which keeps one credential per
// placement and tells usage which quota the agent uses.
func (s *Server) loginDiagnostics(ctx context.Context) []*v1.Diagnostic {
	if caller(ctx).principal.item() {
		return nil
	}
	record, err := s.Local.PlacementProfiles(ctx)
	if err != nil {
		return nil
	}
	notes := []string{}
	for _, profile := range record.Profiles {
		for _, variable := range slices.Sorted(maps.Keys(profile.EnvironmentSecrets)) {
			if driver, support, ok := agentdriver.LoginVariable(variable); ok {
				notes = append(notes, fmt.Sprintf("placement profile %s maps %s, the %s driver's login, to secret %s; agent logins are meant for accounts: wi account login %s/NAME --place %s, and an agent profile that names the account", profile.Name, variable, driver, profile.EnvironmentSecrets[variable], support.Provider, profile.Name))
			}
		}
	}
	if len(notes) == 0 {
		return nil
	}
	// A note, not a failure: the mapping still works.
	return []*v1.Diagnostic{{Check: "agent logins", Ok: true, Detail: "note: " + strings.Join(notes, "; ")}}
}
