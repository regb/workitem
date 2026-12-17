package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/proto"
)

// piLogin is a ChatGPT sign-in as Pi saves it in auth.json.
func piLogin(refresh string) []byte {
	return []byte(`{"openai-codex":{"type":"oauth","refresh":"` + refresh + `","access":"at-` + refresh + `","expires":1}}`)
}

// Each provider takes the credential kinds its driver reads: a ChatGPT
// account a login, never a token; an API-key account a token, never a
// login or a host directory. A Pi profile names only Pi providers.
func TestPiAccountsTakeTheirKinds(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	for _, account := range []string{"chatgpt/work", "openai-api/api", "anthropic-api/api"} {
		call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: account})
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "anthropic/sub"})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/work", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Token{Token: []byte("x")}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "openai-api/api", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{}}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "openai-api/api", Placement: "local", Credential: &v1.SetAccountCredentialRequest_ConfigDir{ConfigDir: t.TempDir()}})
	for _, bad := range []string{`{}`, `{"openai":{"type":"api_key","key":"k"}}`, `not json`} {
		refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/work", Placement: "local", Driver: "pi", Credential: &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{Content: []byte(bad)}}})
	}
	set := call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/work", Placement: "local", Driver: "pi", Credential: &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{}}})
	if c := set.Account.GetCredentials(); len(c) != 1 || c[0].Kind != v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_LOGIN || c[0].LoginSet || c[0].LoginDir != filepath.Join(f.Paths.DataStateRoot, "logins", "local", "chatgpt", "work", "pi") {
		t.Fatalf("login before signing in: %v", set)
	}
	profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "pi-work", Driver: "pi", Account: "chatgpt/work"}})
	profiles = call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	refused(t, connect.CodeInvalidArgument, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "pi-claude", Driver: "pi", Account: "claude/x"}})
}

// A ChatGPT account's login on the host: one sign-in, sent once, kept in a
// directory wi keeps for the placement; the agent is told its path and
// gets a Pi agent directory of the account's own, never the user's. No
// response, record or event holds the login. Logging out removes it.
func TestPiLoginAccountOnTheHost(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	refresh := testSecret(t, "chatgpt-login")
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "chatgpt/work"})
	profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "pi-work", Driver: "pi", Account: "chatgpt/work"}})
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "On ChatGPT", AgentProfile: "pi-work"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id}).Job)

	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/work", Placement: "local", Driver: "pi", Credential: &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{}}})
	_, err := f.Clients.Agents.StartAgent(t.Context(), connect.NewRequest(&v1.StartAgentRequest{ItemId: item.Id, Mode: v1.AgentMode_AGENT_MODE_HEADLESS}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "wi account login chatgpt/work --place local --driver pi --login") {
		t.Fatalf("start before signing in: %v", err)
	}
	set := call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/work", Placement: "local", Driver: "pi", Credential: &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{Content: piLogin(refresh)}}})
	dir := filepath.Join(f.Paths.DataStateRoot, "logins", "local", "chatgpt", "work", "pi")
	if c := set.Account.GetCredentials(); len(c) != 1 || !c[0].LoginSet || c[0].LoginDir != dir {
		t.Fatalf("login: %v", set)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("login directory: %v %v", info, err)
	}
	// Setting the login again without content keeps it.
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/work", Placement: "local", Driver: "pi", Credential: &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{}}})
	if data, err := os.ReadFile(filepath.Join(dir, "auth.json")); err != nil || string(data) != string(piLogin(refresh)) {
		t.Fatalf("login file: %v", err)
	}

	startAgent(t, f, item.Id)
	send(t, f, item.Id, "run command env")
	env := lastAnswer(t, f, item.Id)
	if !strings.Contains(env, "WI_ACCOUNT_LOGIN="+filepath.Join(dir, "auth.json")+"\n") || !strings.Contains(env, "PI_CODING_AGENT_DIR="+filepath.Join(f.Paths.DataStateRoot, "accounts", "chatgpt", "work", "pi")+"\n") {
		t.Fatalf("the agent's environment:\n%s", env)
	}
	responses := []proto.Message{set,
		call(t, f.Clients.Accounts.ListAccounts, &v1.ListAccountsRequest{}),
		call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}),
		call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}),
		call(t, f.Clients.Items.ListItemEvents, &v1.ListItemEventsRequest{ItemId: item.Id})}
	noValueSaid(t, refresh, responses...)
	if strings.Contains(env, refresh) {
		t.Fatal("the login's content reached the agent's environment")
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id})
	noValueIn(t, refresh, dir, f.Root)

	call(t, f.Clients.Accounts.DeleteAccountCredential, &v1.DeleteAccountCredentialRequest{Account: "chatgpt/work", Placement: "local", Driver: "pi"})
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the login outlived its credential: %v", err)
	}
}

// In a Seatbelt sandbox, the agent is granted the account's login
// directory, which it shares with every agent of the placement: it can
// write there, as Pi's refresh and lock do.
func TestPiLoginCrossesIntoASandbox(t *testing.T) {
	f := newSandboxFixture(t, "sandbox-login", "none")
	refresh := testSecret(t, "sandbox-login")
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "chatgpt/boxed"})
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/boxed", Placement: "sandboxed", Driver: "pi", Credential: &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{Content: piLogin(refresh)}}})
	profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "pi-boxed", Driver: "pi", Account: "chatgpt/boxed"}})
	profiles = call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.SetDefaultAgentProfile, &v1.SetDefaultAgentProfileRequest{ExpectedRevision: profiles.Revision, Name: "pi-boxed"})
	item, _ := f.start(t, "Sandboxed on a ChatGPT login")
	startAgent(t, f.Fixture, item.Id)
	dir := filepath.Join(f.Paths.DataStateRoot, "logins", "sandboxed", "chatgpt", "boxed", "pi")
	f.prompt(t, item.Id, "run command env")
	env := lastAnswer(t, f.Fixture, item.Id)
	if !strings.Contains(env, "WI_ACCOUNT_LOGIN="+filepath.Join(dir, "auth.json")) || strings.Contains(env, filepath.Join("accounts", "chatgpt", "boxed")) {
		t.Fatalf("the sandboxed agent's environment:\n%s", env)
	}
	f.prompt(t, item.Id, "run command mkdir "+filepath.Join(dir, "auth.json.lock"))
	if info, err := os.Stat(filepath.Join(dir, "auth.json.lock")); err != nil || !info.IsDir() {
		t.Fatalf("the sandboxed agent could not take the login's lock: %v\n%s", err, lastAnswer(t, f.Fixture, item.Id))
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id})
}

// One ChatGPT subscription serves Codex and Pi: one account, whose
// credentials are each harness's own sign-in on a placement, and an API
// key any harness takes. A sign-in names its harness when several share
// the account; a logout without one removes only an unambiguous one.
func TestOneSubscriptionServesSeveralHarnesses(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "chatgpt/me"})
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "openai-api/work"})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "codex/me"})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/me", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Native{Native: true}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/me", Placement: "local", Driver: "claude", Credential: &v1.SetAccountCredentialRequest_Native{Native: true}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/me", Placement: "local", Driver: "codex", Credential: &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{}}})
	call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/me", Placement: "local", Driver: "codex", Credential: &v1.SetAccountCredentialRequest_Native{Native: true}})
	set := call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "chatgpt/me", Placement: "local", Driver: "pi", Credential: &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{Content: piLogin(testSecret(t, "shared"))}}})
	c := set.Account.GetCredentials()
	if len(c) != 2 || c[0].Driver != "codex" || c[0].Kind != v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_NATIVE || c[1].Driver != "pi" || !c[1].LoginSet || c[1].LoginDir != filepath.Join(f.Paths.DataStateRoot, "logins", "local", "chatgpt", "me", "pi") {
		t.Fatalf("credentials = %v", c)
	}
	if d := set.Account.GetDrivers(); len(d) != 2 || d[0] != "codex" || d[1] != "pi" {
		t.Fatalf("drivers = %v", d)
	}
	listed := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: listed.Revision, Profile: &v1.AgentProfile{Name: "pi-me", Driver: "pi", Account: "chatgpt/me"}})

	// An API key is any harness's: one token, without a driver.
	key := call(t, f.Clients.Accounts.SetAccountCredential, &v1.SetAccountCredentialRequest{Account: "openai-api/work", Placement: "local", Credential: &v1.SetAccountCredentialRequest_Token{Token: []byte(testSecret(t, "key"))}})
	if k := key.Account.GetCredentials(); len(k) != 1 || k[0].Driver != "" || k[0].Secret != "acct-openai-api-work-local" {
		t.Fatalf("key = %v", k)
	}

	// Two sign-ins on one placement: a logout names the harness.
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.DeleteAccountCredential, &v1.DeleteAccountCredentialRequest{Account: "chatgpt/me", Placement: "local"})
	out := call(t, f.Clients.Accounts.DeleteAccountCredential, &v1.DeleteAccountCredentialRequest{Account: "chatgpt/me", Placement: "local", Driver: "pi"})
	if c := out.Account.GetCredentials(); len(c) != 1 || c[0].Driver != "codex" {
		t.Fatalf("after pi's logout = %v", c)
	}
	out = call(t, f.Clients.Accounts.DeleteAccountCredential, &v1.DeleteAccountCredentialRequest{Account: "chatgpt/me", Placement: "local"})
	if len(out.Account.GetCredentials()) != 0 {
		t.Fatalf("after the last logout = %v", out.Account.GetCredentials())
	}
}
