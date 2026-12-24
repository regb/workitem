package daemonapi_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/usage"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Accounts are a person's, and changing them the installation admin's: an
// item's agent and the web listener can do neither. A profile names only an
// account that exists, of its driver's provider.
func TestAccountsAreAPersons(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	put := call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "claude/second", Label: "Second"})
	if put.Account.GetName() != "claude/second" || put.Account.GetProvider() != "claude" || put.Account.GetLabel() != "Second" {
		t.Fatalf("put: %v", put)
	}
	for _, bad := range []string{"claude", "claude/", "Claude/x", "claude/x/y", "../x", "unknown/x"} {
		refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: bad})
	}
	refused(t, connect.CodeNotFound, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/absent", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Native{Native: true}})
	refused(t, connect.CodeNotFound, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/second", Placement: "nowhere", Credential: &v1.SetAccountCredentialRequest_Native{Native: true}})
	refused(t, connect.CodeNotFound, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/second", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Secret{Secret: "unset"}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/second", Placement: "local", Credential: &v1.SetAccountCredentialRequest_ConfigDir{ConfigDir: "relative"}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/second", Placement: "local"})
	native := call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/second", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Native{Native: true}})
	if c := native.Account.GetCredentials(); len(c) != 1 || c[0].Placement != "local" || c[0].Kind != v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_NATIVE {
		t.Fatalf("native: %v", native)
	}

	// The default profile is the fake pi driver's: no accounts.
	refused(t, connect.CodeInvalidArgument, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{}).Revision, Profile: &v1.AgentProfile{Name: "test", Driver: "pi", Account: "claude/second"}})

	item, _ := activeItem(t, f, f.Repository(t, "test"), "agent")
	agent, _ := f.AgentClients(t, item.Id)
	refused(t, connect.CodePermissionDenied, agent.Accounts.ListAccounts, &v1.ListAccountsRequest{})
	refused(t, connect.CodePermissionDenied, agent.Accounts.PutAccount, &v1.PutAccountRequest{Account: "claude/agent"})
	refused(t, connect.CodePermissionDenied, agent.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/second", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Token{Token: []byte("x")}})
	refused(t, connect.CodePermissionDenied, agent.Accounts.DeleteAccountCredential, &v1.DeleteAccountCredentialRequest{Account: "claude/second", Placement: "local"})
	refused(t, connect.CodePermissionDenied, agent.Accounts.DeleteAccount, &v1.DeleteAccountRequest{Account: "claude/second"})
	refused(t, connect.CodePermissionDenied, agent.Accounts.StartAccountSignIn, &v1.StartAccountSignInRequest{Account: "claude/second", Placement: "local"})
	// The web's Settings page lists accounts and signs agents in, as the
	// operator it serves.
	web := f.WebClients(t)
	if listed, err := web.Accounts.ListAccounts(t.Context(), connect.NewRequest(&v1.ListAccountsRequest{})); err != nil || len(listed.Msg.Accounts) == 0 {
		t.Fatalf("the web listener did not list accounts: %v", err)
	}

	call(t, f.Clients.Accounts.DeleteAccountCredential, &v1.DeleteAccountCredentialRequest{Account: "claude/second", Placement: "local"})
	refused(t, connect.CodeNotFound, f.Clients.Accounts.DeleteAccountCredential, &v1.DeleteAccountCredentialRequest{Account: "claude/second", Placement: "local"})
	call(t, f.Clients.Accounts.DeleteAccount, &v1.DeleteAccountRequest{Account: "claude/second"})
	if listed := call(t, f.Clients.Accounts.ListAccounts, &v1.ListAccountsRequest{}); len(listed.Accounts) != 0 {
		t.Fatalf("after delete: %v", listed)
	}
}

// Two Claude accounts run agents side by side on the host: each agent gets
// its own account's token and a configuration directory of the account's
// own, never ~/.claude, and nothing of wi records a token. An agent whose
// account has no credential on its placement does not start, and says what
// to run.
func TestTwoAccountsRunAgentsSideBySide(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithClaudeDriver())
	repo := f.Repository(t, "test")
	values := map[string]string{"second": testSecret(t, "second"), "third": testSecret(t, "third")}
	items := map[string]string{}
	for _, name := range []string{"second", "third"} {
		account := "claude/" + name
		call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: account})
		profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
		call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "claude-" + name, Driver: "claude", Account: account}})
		item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "On " + account, AgentProfile: "claude-" + name}).Item
		call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
		apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id}).Job)
		items[name] = item.Id
	}
	profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	refused(t, connect.CodeNotFound, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "claude-absent", Driver: "claude", Account: "claude/absent"}})

	// No credential on local: the start fails with what to run.
	_, err := f.Clients.Agents.StartAgent(t.Context(), connect.NewRequest(&v1.StartAgentRequest{ItemId: items["second"], Mode: v1.AgentMode_AGENT_MODE_HEADLESS}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "wi account login claude/second --place local") {
		t.Fatalf("start without a credential: %v", err)
	}
	// An account a profile names is not removed.
	refused(t, connect.CodeFailedPrecondition, f.Clients.Accounts.DeleteAccount, &v1.DeleteAccountRequest{Account: "claude/second"})

	responses := []proto.Message{}
	for _, name := range []string{"second", "third"} {
		set := call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/" + name, Placement: "local", Credential: &v1.SetAccountCredentialRequest_Token{Token: []byte(values[name] + "\n")}})
		c := set.Account.GetCredentials()
		if len(c) != 1 || c[0].Kind != v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_TOKEN || c[0].Secret != "acct-claude-"+name+"-local" || !c[0].OwnedSecret || !c[0].SecretSet {
			t.Fatalf("credential: %v", set)
		}
		responses = append(responses, set)
	}
	for _, name := range []string{"second", "third"} {
		startAgent(t, f, items[name])
		send(t, f, items[name], "run command env")
		env := lastAnswer(t, f, items[name])
		dir := filepath.Join(f.Paths.DataStateRoot, "accounts", "claude", name)
		if !strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN="+values[name]+"\n") || !strings.Contains(env, "CLAUDE_CONFIG_DIR="+dir+"\n") {
			t.Fatalf("account %s's agent environment:\n%s", name, env)
		}
		for other, value := range values {
			if other != name && strings.Contains(env, value) {
				t.Fatalf("account %s's agent has %s's token", name, other)
			}
		}
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("configuration directory %s: %v %v", dir, info, err)
		}
		responses = append(responses,
			call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: items[name]}),
			call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: items[name]}),
			call(t, f.Clients.Items.ListItemEvents, &v1.ListItemEventsRequest{ItemId: items[name]}))
	}
	listed := call(t, f.Clients.Accounts.ListAccounts, &v1.ListAccountsRequest{})
	if len(listed.Accounts) != 2 || len(listed.Accounts[0].Profiles) != 1 || listed.Accounts[0].Profiles[0] != "claude-second" {
		t.Fatalf("listed: %v", listed)
	}
	responses = append(responses, listed, call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{}), call(t, f.Clients.System.RunDiagnostics, &v1.RunDiagnosticsRequest{}))
	for _, value := range values {
		noValueSaid(t, value, responses...)
	}
	for _, name := range []string{"second", "third"} {
		call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: items[name]})
	}
	for _, value := range values {
		noValueIn(t, value, filepath.Join(f.DataRoot(), "secrets"), f.Root)
	}

	// Logging out removes the account's own secret; the start then fails.
	call(t, f.Clients.Accounts.DeleteAccountCredential, &v1.DeleteAccountCredentialRequest{Account: "claude/third", Placement: "local"})
	if _, err := os.Stat(filepath.Join(f.DataRoot(), "secrets", "acct-claude-third-local")); !os.IsNotExist(err) {
		t.Fatalf("the account's secret outlived its credential: %v", err)
	}
	_, err = f.Clients.Agents.StartAgent(t.Context(), connect.NewRequest(&v1.StartAgentRequest{ItemId: items["third"], Mode: v1.AgentMode_AGENT_MODE_HEADLESS}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "wi account login claude/third --place local") {
		t.Fatalf("start after logout: %v", err)
	}
}

// In a Seatbelt sandbox, which passes only what is named, the account's
// token crosses into the agent's environment, and the slot keeps its own
// configuration directory.
func TestAccountTokenCrossesIntoASandbox(t *testing.T) {
	value := testSecret(t, "sandbox-account")
	f := newSandboxFixture(t, "sandbox-account", "none", apitest.WithClaudeDriver())
	actAsClaude(t, f.Fixture, "sandboxed")
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "claude/boxed"})
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/boxed", Placement: "sandboxed", Credential: &v1.SetAccountCredentialRequest_Token{Token: []byte(value)}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/boxed", Placement: "sandboxed", Credential: &v1.SetAccountCredentialRequest_ConfigDir{ConfigDir: t.TempDir()}})
	profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "claude-boxed", Driver: "claude", Account: "claude/boxed"}})
	profiles = call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.SetDefaultAgentProfile, &v1.SetDefaultAgentProfileRequest{ExpectedRevision: profiles.Revision, Name: "claude-boxed"})
	item, _ := f.start(t, "Sandboxed on an account")
	startAgent(t, f.Fixture, item.Id)
	f.prompt(t, item.Id, "run command env")
	env := lastAnswer(t, f.Fixture, item.Id)
	if !strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN="+value) || strings.Contains(env, filepath.Join("accounts", "claude", "boxed")) {
		t.Fatalf("the sandboxed agent's environment:\n%s", env)
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id})
	noValueIn(t, value, filepath.Join(f.DataRoot(), "secrets"), f.Root, f.slots)
}

// Over the relayed transport the account's token travels on the slot
// channel into the agent's environment, and is written nowhere in the slot.
func TestAccountTokenCrossesTheRelay(t *testing.T) {
	value := testSecret(t, "relayed-account")
	f := newRelayedFixture(t, "relayed-account", apitest.WithClaudeDriver())
	actAsClaude(t, f.Fixture, "relayed")
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "claude/relayed"})
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/relayed", Placement: "relayed", Credential: &v1.SetAccountCredentialRequest_Token{Token: []byte(value)}})
	profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "claude-relayed", Driver: "claude", Account: "claude/relayed"}})
	profiles = call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.SetDefaultAgentProfile, &v1.SetDefaultAgentProfileRequest{ExpectedRevision: profiles.Revision, Name: "claude-relayed"})
	item := f.start(t, "Relayed on an account")
	startAgent(t, f.Fixture, item.Id)
	f.prompt(t, item.Id, "run command env")
	if env := lastAnswer(t, f.Fixture, item.Id); !strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN="+value) {
		t.Fatalf("the relayed agent's environment:\n%s", env)
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id})
	noValueIn(t, value, filepath.Join(f.DataRoot(), "secrets"), f.Root, f.slots)
}

// actAsClaude has the test driver run as Claude in a placement's slots,
// where it runs under another name.
func actAsClaude(t *testing.T, f *apitest.Fixture, placement string) {
	t.Helper()
	for _, p := range call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{}).Profiles {
		if p.Name == placement {
			if p.Environment == nil {
				p.Environment = map[string]string{}
			}
			p.Environment["APITEST_DRIVER"] = "claude"
			call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: p})
			return
		}
	}
	t.Fatalf("no placement profile %s", placement)
}

// A usage limit blocks only the item that hit it, and the blocker waits on
// that item's account: the provider's own login having quota left does not
// clear it, the account's quota does.
func TestUsageBlockerWaitsOnItsAccount(t *testing.T) {
	f := apitest.New(t)
	ctx := context.Background()
	core := f.Core().LocalClient()
	if _, err := core.ChangeAccount(ctx, coordinator.ChangeAccountCommand{Put: &model.Account{Provider: "claude", Name: "second"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := core.ChangeAgentProfile(ctx, coordinator.ChangeAgentProfileCommand{Put: &model.AgentProfile{Name: "claude-second", Driver: "claude", Account: "claude/second"}}); err != nil {
		t.Fatal(err)
	}
	repo := f.Repository(t, "test")
	limited := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Limited", AgentProfile: "claude-second"}).Item
	other := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Other"}).Item
	for _, id := range []string{limited.Id, other.Id} {
		call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	}
	window := func(remaining float64) []*v1.UsageWindow {
		return []*v1.UsageWindow{{RemainingPercent: proto.Float64(remaining), ResetsAt: timestamppb.New(time.Now().Add(time.Hour))}}
	}
	usage := func(own, second float64) *v1.GetUsageResponse {
		return &v1.GetUsageResponse{Enabled: true, Quotas: []*v1.UsageQuota{{Provider: "claude", Windows: window(own)}, {Provider: "claude", AccountName: "claude/second", Windows: window(second)}}}
	}
	f.API().SetUsageCheck(func(context.Context, bool) (*v1.GetUsageResponse, error) { return usage(50, 0), nil })
	f.API().SetUsageResult(usage(50, 0), time.Now())

	m, err := f.App().Store.LoadManifest(limited.Id)
	if err != nil {
		t.Fatal(err)
	}
	failed := time.Now().Add(-time.Minute)
	f.API().BlockOnUsage(ctx, m, coordinator.AgentObservation{Status: "problem", FailureReason: "usage_limit", FailureProvider: "claude", LastActivityAt: &failed}, time.Now())
	got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: limited.Id}).Item
	if len(got.Blockers) != 1 || got.Blockers[0].Account != "claude/second" || got.Blockers[0].Provider != "claude" {
		t.Fatalf("blockers: %v", got.Blockers)
	}
	// The account's window is exhausted: the blocker waits for its reset.
	if until := got.Blockers[0].Until.AsTime(); until.Before(time.Now().Add(50 * time.Minute)) {
		t.Fatalf("the blocker waits until %v, not the account's reset", until)
	}
	if blockers := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: other.Id}).Item.Blockers; len(blockers) != 0 {
		t.Fatalf("another item was blocked: %v", blockers)
	}
	m, err = f.App().Store.LoadManifest(limited.Id)
	if err != nil {
		t.Fatal(err)
	}
	blocker := m.Blockers[0]
	past := time.Now().Add(-time.Second)
	blocker.Until = &past
	// The provider's own login has quota left; the account does not.
	f.API().SetUsageResult(usage(50, 0), time.Now())
	f.API().ClearUsageBlocker(ctx, m, blocker, time.Now())
	if blockers := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: limited.Id}).Item.Blockers; len(blockers) != 1 {
		t.Fatalf("cleared on another login's quota: %v", blockers)
	}
	f.API().SetUsageResult(usage(0, 40), time.Now())
	f.API().ClearUsageBlocker(ctx, m, blocker, time.Now())
	if blockers := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: limited.Id}).Item.Blockers; len(blockers) != 0 {
		t.Fatalf("the account's quota is back: %v", blockers)
	}
}

// The daemon checks each account's usage with a credential it has on its
// own host that can read it, for the whole account: a native one is the
// provider's own login, a configuration directory is that directory. A
// token cannot read usage: an account with tokens only, or nothing, says
// plainly that its limits come only from its agents' limit notices.
func TestAccountUsageIsCheckedWithEachAccountsCredential(t *testing.T) {
	f := apitest.New(t)
	ctx := context.Background()
	value := testSecret(t, "usage")
	dir := t.TempDir()
	for _, account := range []string{"claude/main", "claude/dir", "claude/token", "claude/none", "claude/mixed"} {
		call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: account})
	}
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "second", Driver: "host"}})
	mixedDir := t.TempDir()
	// A token listed first, on a host placement, does not hide the
	// configuration directory that can read the account's usage.
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/mixed", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Token{Token: []byte(value)}})
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/mixed", Placement: "second", Credential: &v1.SetAccountCredentialRequest_ConfigDir{ConfigDir: mixedDir}})
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/main", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Native{Native: true}})
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/dir", Placement: "local", Credential: &v1.SetAccountCredentialRequest_ConfigDir{ConfigDir: dir}})
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/token", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Token{Token: []byte(value)}})
	runs := map[string]map[string]string{}
	f.API().SetUsagePlugin(func(_ context.Context, _ plugin.Spec, args []string, set map[string]string) (usage.Snapshot, error) {
		if strings.Join(args, " ") != "--json show --provider claude" {
			t.Errorf("plugin arguments: %v", args)
		}
		runs[set["CLAUDE_CONFIG_DIR"]] = set
		result := usage.QuotaResult{Provider: "claude", Windows: []usage.Window{{ID: "five_hour", RemainingPercent: proto.Float64(42)}}}
		if set["CLAUDE_CODE_OAUTH_TOKEN"] != "" {
			result = usage.QuotaResult{Provider: "claude", Windows: []usage.Window{}, Error: &usage.QuotaError{Code: usage.Unavailable, Message: "Native Claude returned no plan limits."}}
		}
		return usage.Snapshot{SchemaVersion: 1, Results: []usage.QuotaResult{result}}, nil
	})
	own := &v1.UsageQuota{Provider: "claude", Account: "claude:abc", Windows: []*v1.UsageWindow{{Id: "five_hour", RemainingPercent: proto.Float64(10)}}}
	quotas := map[string]*v1.UsageQuota{}
	for _, quota := range f.API().CheckAccountUsage(ctx, []*v1.UsageQuota{own}) {
		quotas[quota.AccountName] = quota
	}
	if q := quotas["claude/main"]; q == nil || q.GetWindows()[0].GetRemainingPercent() != 10 {
		t.Fatalf("native account: %v", q)
	}
	if q := quotas["claude/dir"]; q == nil || q.GetWindows()[0].GetRemainingPercent() != 42 || runs[dir] == nil || runs[dir]["CLAUDE_CODE_OAUTH_TOKEN"] != "" {
		t.Fatalf("configuration directory account: %v, runs %v", q, runs)
	}
	if q := quotas["claude/mixed"]; q == nil || q.ErrorCode != "" || q.GetWindows()[0].GetRemainingPercent() != 42 || runs[mixedDir] == nil || runs[mixedDir]["CLAUDE_CODE_OAUTH_TOKEN"] != "" {
		t.Fatalf("account with a token and a configuration directory: %v, runs %v", q, runs)
	}
	if q := quotas["claude/token"]; q == nil || q.ErrorCode == "" || !strings.Contains(q.ErrorMessage, "known only from its agents' limit notices") {
		t.Fatalf("token account: %v", q)
	}
	for _, set := range runs {
		if set["CLAUDE_CODE_OAUTH_TOKEN"] != "" {
			t.Fatalf("usage was read with a token: %v", runs)
		}
	}
	if q := quotas["claude/none"]; q == nil || q.ErrorCode == "" || !strings.Contains(q.ErrorMessage, "limit notices") {
		t.Fatalf("account without credentials: %v", q)
	}
	noValueSaid(t, value, &v1.GetUsageResponse{Quotas: []*v1.UsageQuota{quotas["claude/main"], quotas["claude/dir"], quotas["claude/token"], quotas["claude/none"], quotas["claude/mixed"]}})
}

// An agent whose account has no login on the item's machine is refused
// before the item claims a workspace, so the item can still be started on the
// machine that has it, with the message it was given.
func TestAWrongMachineDoesNotPinTheItem(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithClaudeDriver())
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "macbook", Driver: "host"}})
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "claude/mac"})
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "claude/mac", Placement: "macbook", Credential: &v1.SetAccountCredentialRequest_Native{Native: true}})
	profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "claude-mac", Driver: "claude", Account: "claude/mac"}})
	created := call(t, f.Clients.Lifecycle.CreateAndStartItem, &v1.CreateAndStartItemRequest{
		Item:  &v1.CreateItemRequest{RepositoryId: f.Repository(t, "test"), Title: "Check the machine", AgentProfile: "claude-mac"},
		Start: &v1.StartOptions{Prompt: "first", Mode: headless, ClientMessageId: "m1"},
	})
	if done := failedStart(t, f, created.Job); !strings.Contains(done.Error, "only on macbook: place the item there") {
		t.Fatalf("start: %v", done)
	}
	item := created.Item.Id
	if claim := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item}).Item.Checkout.Claim; claim != nil {
		t.Fatalf("the refused start claimed %v", claim)
	}
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{PlacementProfile: "macbook", Mode: headless}}).Job)
	deliveredOnce(t, f, item, "first")
	if claim := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item}).Item.Checkout.Claim; claim.GetPlacement().GetProfile() != "macbook" {
		t.Fatalf("started on %v", claim)
	}
}
