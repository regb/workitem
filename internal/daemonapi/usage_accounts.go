package daemonapi

import (
	"context"
	"slices"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/usage/providers"
	"google.golang.org/protobuf/proto"
)

// noticesOnlyNote says why an account has no usage: none of its
// credentials can read it on the daemon's host. All of an account's
// credentials share its quota, so its agents' limit notices tell it.
const noticesOnlyNote = "none of this account's credentials can read its plan's usage on the daemon's host (a setup-token lets Claude run agents, not read usage); its limits are known only from its agents' limit notices. A native or configuration directory login on a host placement would read them for the whole account"

// usageCredential is the credential the daemon reads an account's usage
// with on its own host, for the whole account, since all its credentials
// share its quota: a native or configuration directory one on a host
// placement without isolation, else a login whose file the usage plugin
// reads (agy's). A token cannot read usage. Every driver of the account
// reads the same quota, so a Codex login on the host reads it for Pi
// agents of the account too.
func usageCredential(account model.Account, support agentdriver.AccountSupport, placements model.PlacementProfiles) (model.AccountCredential, bool) {
	for _, c := range account.Credentials {
		if c.Kind != model.CredentialNative && c.Kind != model.CredentialConfigDir {
			continue
		}
		if p, ok := placements.Find(c.Placement); ok && p.Driver == "host" && (p.Isolation == "" || p.Isolation == "none") {
			return c, true
		}
	}
	// A login's file is on the daemon's host, whatever its placement.
	if support.QuotaProvider == "antigravity" {
		for _, c := range account.Credentials {
			if c.Kind == model.CredentialLogin {
				return c, true
			}
		}
	}
	return model.AccountCredential{}, false
}

// checkAccountUsage checks each account's usage with a credential it has
// on the daemon's host that can read it. A native one is the provider's
// own login, whose quota defaults already holds. Every result names its
// account; one with no such credential says its limits come only from its
// agents' limit notices.
func (s *Server) checkAccountUsage(ctx context.Context, spec plugin.Spec, refresh bool, defaults []*v1.UsageQuota) []*v1.UsageQuota {
	accounts, err := s.Local.Accounts(ctx)
	if err != nil || len(accounts.Accounts) == 0 {
		return nil
	}
	placements, err := s.Local.PlacementProfiles(ctx)
	if err != nil {
		return nil
	}
	out := []*v1.UsageQuota{}
	for _, account := range accounts.Accounts {
		support, ok := credentialSupport(account.Provider, "")
		if !ok {
			continue
		}
		unknown := func(message string) {
			out = append(out, &v1.UsageQuota{Provider: account.Provider, AccountName: account.ID(), Windows: []*v1.UsageWindow{}, ErrorCode: "unavailable", ErrorMessage: message})
		}
		if support.QuotaProvider == "" {
			unknown("an API key has no subscription quota to check; wi learns the account's limits from its agents' limit notices")
			continue
		}
		credential, ok := usageCredential(account, support, placements)
		if !ok {
			unknown(noticesOnlyNote)
			continue
		}
		// The variables of the credential's driver, cleared but for its own
		// directory, which the usage plugin reads as that driver's.
		if own, ok := credentialSupport(account.Provider, credential.Driver); ok {
			support.TokenVariable, support.ConfigDirVariable = own.TokenVariable, own.ConfigDirVariable
		}
		set := map[string]string{}
		for _, variable := range []string{support.TokenVariable, support.ConfigDirVariable} {
			if variable != "" {
				set[variable] = ""
			}
		}
		switch credential.Kind {
		case model.CredentialNative:
			at := slices.IndexFunc(defaults, func(q *v1.UsageQuota) bool { return q.Provider == support.QuotaProvider && q.AccountName == "" })
			if at < 0 {
				unknown("the usage plugin reports no " + support.QuotaProvider + " login on the daemon's host")
				continue
			}
			quota := proto.Clone(defaults[at]).(*v1.UsageQuota)
			quota.AccountName = account.ID()
			out = append(out, quota)
			continue
		case model.CredentialConfigDir:
			set[support.ConfigDirVariable] = credential.ConfigDir
		case model.CredentialLogin:
			if s.App == nil {
				unknown("the daemon keeps no login directories")
				continue
			}
			// agy's sign-in file in the login directory, read as the usage
			// plugin reads agy's own; only the account's agents renew it.
			set[providers.AntigravityLoginVariable] = s.App.AccountLoginDir(credential.Placement, account.Provider, account.Name, credential.Driver)
		default:
			continue
		}
		args := []string{"--json", "show", "--provider", support.QuotaProvider}
		if refresh {
			args = append(args, "--refresh")
		}
		snapshot, err := s.runUsagePlugin(ctx, spec, args, set)
		if err != nil {
			unknown(err.Error())
			continue
		}
		found := false
		for _, result := range snapshot.Results {
			if result.Provider != support.QuotaProvider {
				continue
			}
			quota := usageQuota(result)
			quota.AccountName = account.ID()
			out = append(out, quota)
			found = true
		}
		if !found {
			unknown("the usage plugin reported nothing for the account")
		}
	}
	return out
}
