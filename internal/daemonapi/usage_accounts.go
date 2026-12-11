package daemonapi

import (
	"context"
	"fmt"
	"os"
	"slices"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/plugin"
	"google.golang.org/protobuf/proto"
)

// tokenUsageNote says why a setup-token's account has no usage: Claude
// gives such a token inference only, not the profile scope its usage
// report needs.
const tokenUsageNote = "this account's credential is a setup-token, which lets Claude run agents but not read the plan's usage; wi learns the account's limits from its agents' limit notices"

// usageCredential is the credential the daemon checks an account's usage
// with on its own host: the one on a host placement, else any token.
func usageCredential(account model.Account, placements model.PlacementProfiles) (model.AccountCredential, bool) {
	var token *model.AccountCredential
	for i, c := range account.Credentials {
		if p, ok := placements.Find(c.Placement); ok && p.Driver == "host" && (p.Isolation == "" || p.Isolation == "none") {
			return c, true
		}
		if c.Kind == model.CredentialToken && token == nil {
			token = &account.Credentials[i]
		}
	}
	if token != nil {
		return *token, true
	}
	return model.AccountCredential{}, false
}

// checkAccountUsage checks each account's usage with the credential it
// has on the daemon's host. A native one is the provider's own login,
// whose quota defaults already holds. Every result names its account.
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
			unknown("the account has no credential the daemon can check usage with on its host: give it one on a host placement, or a token")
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
		case model.CredentialToken:
			if s.App == nil || s.App.Secrets == nil {
				unknown("the daemon has no secret store")
				continue
			}
			values, err := s.App.Secrets.Resolve(map[string]string{support.TokenVariable: credential.Secret})
			if err != nil {
				unknown(fmt.Sprintf("the account's token on placement %s is not readable: %v", credential.Placement, err))
				continue
			}
			dir := s.App.AccountConfigDir(account.Provider, account.Name)
			if dir == "" || os.MkdirAll(dir, 0o700) != nil {
				unknown("the daemon cannot prepare the account's configuration directory")
				continue
			}
			set[support.TokenVariable], set[support.ConfigDirVariable] = values[support.TokenVariable], dir
		default:
			continue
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
			if credential.Kind == model.CredentialToken && quota.ErrorCode != "" {
				quota.ErrorMessage = tokenUsageNote + " (Claude said: " + quota.ErrorMessage + ")"
			}
			out = append(out, quota)
			found = true
		}
		if !found {
			unknown("the usage plugin reported nothing for the account")
		}
	}
	return out
}
