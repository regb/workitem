package daemonapi

import (
	"context"
	"slices"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/plugin"
	"google.golang.org/protobuf/proto"
)

// noticesOnlyNote says why an account has no usage: none of its
// credentials can read it on the daemon's host. All of an account's
// credentials share its quota, so its agents' limit notices tell it.
const noticesOnlyNote = "none of this account's credentials can read its plan's usage on the daemon's host (a setup-token lets Claude run agents, not read usage); its limits are known only from its agents' limit notices. A native or configuration directory login on a host placement would read them for the whole account"

// usageCredential is the credential the daemon reads an account's usage
// with on its own host, for the whole account, since all its credentials
// share its quota: a native or configuration directory one on a host
// placement without isolation. A token cannot read usage.
func usageCredential(account model.Account, placements model.PlacementProfiles) (model.AccountCredential, bool) {
	for _, c := range account.Credentials {
		if c.Kind != model.CredentialNative && c.Kind != model.CredentialConfigDir {
			continue
		}
		if p, ok := placements.Find(c.Placement); ok && p.Driver == "host" && (p.Isolation == "" || p.Isolation == "none") {
			return c, true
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
		support, ok := agentdriver.AccountProvider(account.Provider)
		if !ok {
			continue
		}
		unknown := func(message string) {
			out = append(out, &v1.UsageQuota{Provider: account.Provider, AccountName: account.ID(), Windows: []*v1.UsageWindow{}, ErrorCode: "unavailable", ErrorMessage: message})
		}
		credential, ok := usageCredential(account, placements)
		if !ok {
			unknown(noticesOnlyNote)
			continue
		}
		set := map[string]string{support.TokenVariable: "", support.ConfigDirVariable: ""}
		switch credential.Kind {
		case model.CredentialNative:
			at := slices.IndexFunc(defaults, func(q *v1.UsageQuota) bool { return q.Provider == account.Provider && q.AccountName == "" })
			if at < 0 {
				unknown("the usage plugin reports no " + account.Provider + " login on the daemon's host")
				continue
			}
			quota := proto.Clone(defaults[at]).(*v1.UsageQuota)
			quota.AccountName = account.ID()
			out = append(out, quota)
			continue
		case model.CredentialConfigDir:
			set[support.ConfigDirVariable] = credential.ConfigDir
		}
		args := []string{"--json", "show", "--provider", account.Provider}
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
			if result.Provider != account.Provider {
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
