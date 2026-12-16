package daemonapi_test

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// testSecret is a value made when the test runs, so that no binary holds it.
func testSecret(t *testing.T, kind string) string {
	t.Helper()
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return "sk-ant-oat01-" + kind + "-" + hex.EncodeToString(b[:])
}

// noValueIn fails the test if any file under roots, but those under the
// secret store and the conversations, holds value: not the database, its
// events, a manifest, a runtime record or a log. A conversation holds what
// the agent wrote, which these tests make print its environment.
func noValueIn(t *testing.T, value string, store string, roots ...string) {
	t.Helper()
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(p string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				if p == store || entry.Name() == "sessions" || entry.Name() == "conversation" {
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			data, err := os.ReadFile(p)
			if err == nil && bytes.Contains(data, []byte(value)) {
				t.Errorf("%s holds the secret's value", p)
			}
			return nil
		})
	}
}

// noValueSaid fails the test if a response holds value.
func noValueSaid(t *testing.T, value string, messages ...proto.Message) {
	t.Helper()
	for _, message := range messages {
		data, err := protojson.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(value)) {
			t.Errorf("%T holds the secret's value: %s", message, data)
		}
	}
}

// Secrets are the installation admin's: an item's agent and the web
// listener can neither set nor list them, and no response carries a value.
func TestSecretsAreTheInstallationAdmins(t *testing.T) {
	t.Parallel()
	value := testSecret(t, "api-test")
	f := apitest.New(t)
	set := call(t, f.Clients.Secrets.SetSecret, &v1.SetSecretRequest{Name: "claude-host1", Value: []byte(value + "\n")})
	if set.Secret.GetName() != "claude-host1" || set.Secret.GetSetAt() == nil || set.Secret.GetOld() {
		t.Fatalf("set: %v", set)
	}
	listed := call(t, f.Clients.Secrets.ListSecrets, &v1.ListSecretsRequest{})
	if len(listed.Secrets) != 1 || listed.Secrets[0].Name != "claude-host1" {
		t.Fatalf("listed: %v", listed)
	}
	noValueSaid(t, value, set, listed)
	store := filepath.Join(f.DataRoot(), "secrets")
	if info, err := os.Stat(store); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("store: %v %v", info, err)
	}
	if info, err := os.Stat(filepath.Join(store, "claude-host1")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("secret file: %v %v", info, err)
	}

	refused(t, connect.CodeInvalidArgument, f.Clients.Secrets.SetSecret, &v1.SetSecretRequest{Name: "../escape", Value: []byte("x")})
	refused(t, connect.CodeInvalidArgument, f.Clients.Secrets.SetSecret, &v1.SetSecretRequest{Name: "empty", Value: []byte("\n")})
	refused(t, connect.CodeNotFound, f.Clients.Secrets.DeleteSecret, &v1.DeleteSecretRequest{Name: "absent"})

	item, _ := activeItem(t, f, f.Repository(t, "test"), "agent")
	agent, _ := f.AgentClients(t, item.Id)
	refused(t, connect.CodePermissionDenied, agent.Secrets.SetSecret, &v1.SetSecretRequest{Name: "claude-host1", Value: []byte("replaced")})
	refused(t, connect.CodePermissionDenied, agent.Secrets.ListSecrets, &v1.ListSecretsRequest{})
	refused(t, connect.CodePermissionDenied, agent.Secrets.DeleteSecret, &v1.DeleteSecretRequest{Name: "claude-host1"})
	// Nor does an agent's diagnostics name them.
	if diagnostics := call(t, agent.System.RunDiagnostics, &v1.RunDiagnosticsRequest{}); strings.Contains(diagnostics.String(), "claude-host1") {
		t.Fatalf("an agent's diagnostics: %v", diagnostics)
	}
	web := f.WebClients(t)
	if _, err := web.Secrets.ListSecrets(t.Context(), connect.NewRequest(&v1.ListSecretsRequest{})); err == nil {
		t.Fatal("the web listener listed secrets")
	}
	if _, err := web.Secrets.SetSecret(t.Context(), connect.NewRequest(&v1.SetSecretRequest{Name: "web", Value: []byte("x")})); err == nil {
		t.Fatal("the web listener set a secret")
	}

	// A person's diagnostics name the secrets profiles miss.
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "keyed", Driver: "host", EnvironmentSecrets: map[string]string{"TOKEN": "unset-one"}}})
	diagnostics := call(t, f.Clients.System.RunDiagnostics, &v1.RunDiagnosticsRequest{})
	found := false
	for _, d := range diagnostics.Diagnostics {
		if d.Check == "secrets" {
			found = !d.Ok && strings.Contains(d.Detail, "unset-one")
		}
	}
	if !found {
		t.Fatalf("diagnostics: %v", diagnostics)
	}
	noValueSaid(t, value, diagnostics)

	// A profile that gives an agent its login through a secret is noted,
	// not refused: accounts are the intended route.
	for _, d := range diagnostics.Diagnostics {
		if d.Check == "agent logins" && strings.Contains(d.Detail, "placement profile keyed") {
			t.Fatalf("a non-login secret noted: %v", d)
		}
	}
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "login", Driver: "host", EnvironmentSecrets: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "claude-host1", "GH_TOKEN": "claude-host1"}}})
	diagnostics = call(t, f.Clients.System.RunDiagnostics, &v1.RunDiagnosticsRequest{})
	noted := false
	for _, d := range diagnostics.Diagnostics {
		if d.Check == "agent logins" {
			noted = d.Ok && strings.Contains(d.Detail, "placement profile login maps CLAUDE_CODE_OAUTH_TOKEN") && strings.Contains(d.Detail, "wi account login claude/NAME --place login") && !strings.Contains(d.Detail, "GH_TOKEN")
		}
	}
	if !noted {
		t.Fatalf("diagnostics: %v", diagnostics)
	}
	if agentDiagnostics := call(t, agent.System.RunDiagnostics, &v1.RunDiagnosticsRequest{}); strings.Contains(agentDiagnostics.String(), "agent logins") {
		t.Fatalf("an agent's diagnostics: %v", agentDiagnostics)
	}
	noValueSaid(t, value, diagnostics)
	call(t, f.Clients.Placements.DeletePlacementProfile, &v1.DeletePlacementProfileRequest{Name: "login"})

	call(t, f.Clients.Secrets.DeleteSecret, &v1.DeleteSecretRequest{Name: "claude-host1"})
	if listed := call(t, f.Clients.Secrets.ListSecrets, &v1.ListSecretsRequest{}); len(listed.Secrets) != 0 {
		t.Fatalf("after delete: %v", listed)
	}
	noValueIn(t, value, store, f.Root)
}

// A profile's environment secrets name stored secrets; the checkouts and
// agents of items placed with it are set up and start only once they are
// set, and their processes get the values in their environment, which
// nothing else of wi records: not the profile, the claim, the item, the
// database or a log.
func TestPlacementSecretsReachTheirAgentsOnly(t *testing.T) {
	t.Parallel()
	value := testSecret(t, "host-placement")
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	keyed := &v1.PlacementProfile{Name: "keyed", Driver: "host", EnvironmentSecrets: map[string]string{"LOGIN_TOKEN": "login"}}
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: keyed})
	listed := call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{})
	shown := false
	for _, p := range listed.Profiles {
		shown = shown || (p.Name == "keyed" && p.EnvironmentSecrets["LOGIN_TOKEN"] == "login")
	}
	if !shown {
		t.Fatalf("listed: %v", listed)
	}
	for _, bad := range []map[string]string{{"WI_TOKEN": "login"}, {"TOKEN": "../login"}, {"A B": "login"}} {
		refused(t, connect.CodeInvalidArgument, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "bad", Driver: "host", EnvironmentSecrets: bad}})
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "bad", Driver: "host", Environment: map[string]string{"TOKEN": "plain"}, EnvironmentSecrets: map[string]string{"TOKEN": "login"}}})

	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "keyed", PlacementProfile: "keyed"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	// Without its secret, the checkout is not set up, and says which; its
	// agent does not start until it is.
	setup := apitest.WaitDone(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id}).Job)
	if setup.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(setup.Error, `"login"`) || !strings.Contains(setup.Error, "LOGIN_TOKEN") {
		t.Fatalf("setup without the secret: %v", setup)
	}
	call(t, f.Clients.Secrets.SetSecret, &v1.SetSecretRequest{Name: "login", Value: []byte(value)})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.SetupWorkspace, &v1.SetupWorkspaceRequest{ItemId: item.Id}).Job)
	startAgent(t, f, item.Id)
	send(t, f, item.Id, "run command env")
	if env := lastAnswer(t, f, item.Id); !strings.Contains(env, "LOGIN_TOKEN="+value) {
		t.Fatalf("the agent's environment lacks the secret:\n%s", env)
	}
	// A command run as the item gets it as well.
	job := apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: item.Id, Command: `echo "token=${LOGIN_TOKEN:+set}"`}).Job)
	if !strings.Contains(job.LogTail, "token=set") {
		t.Fatalf("command:\n%s", job.LogTail)
	}
	got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id})
	if got.Item.GetCheckout().GetClaim().GetPlacement().GetProfile() != "keyed" {
		t.Fatalf("placement: %v", got.Item.GetCheckout().GetClaim())
	}
	agentState := call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id})
	events := call(t, f.Clients.Items.ListItemEvents, &v1.ListItemEventsRequest{ItemId: item.Id})
	noValueSaid(t, value, got, agentState, events, job, call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{}))

	// A grantee who manages the profile cannot change its secrets.
	other, _ := activeItem(t, f, repo, "other")
	agent, _ := f.AgentClients(t, other.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + other.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE, Id: "keyed"}, Level: v1.AccessLevel_ACCESS_LEVEL_MANAGE})
	refused(t, connect.CodePermissionDenied, agent.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "keyed", Driver: "host", EnvironmentSecrets: map[string]string{"LOGIN_TOKEN": "theirs"}}})

	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id})
	noValueIn(t, value, filepath.Join(f.DataRoot(), "secrets"), f.Root)
}

// In a Seatbelt sandbox, which passes only what is named, the secret's
// variable crosses into the agent's environment.
func TestPlacementSecretsCrossIntoASandbox(t *testing.T) {
	value := testSecret(t, "sandbox")
	f := newSandboxFixture(t, "sandbox-secrets", "none")
	listed := call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{})
	for _, p := range listed.Profiles {
		if p.Name == "sandboxed" {
			p.EnvironmentSecrets = map[string]string{"LOGIN_TOKEN": "sandbox-login"}
			call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: p})
		}
	}
	call(t, f.Clients.Secrets.SetSecret, &v1.SetSecretRequest{Name: "sandbox-login", Value: []byte(value)})
	item, _ := f.start(t, "Sandboxed with a login")
	startAgent(t, f.Fixture, item.Id)
	f.prompt(t, item.Id, "run command env")
	if env := lastAnswer(t, f.Fixture, item.Id); !strings.Contains(env, "LOGIN_TOKEN="+value) {
		t.Fatalf("the sandboxed agent's environment lacks the secret:\n%s", env)
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id})
	noValueIn(t, value, filepath.Join(f.DataRoot(), "secrets"), f.Root, f.slots)
}

// Over the relayed transport the value travels on the slot channel, into
// the agent's environment, and is written nowhere in the slot.
func TestPlacementSecretsCrossTheRelay(t *testing.T) {
	value := testSecret(t, "relayed")
	f := newRelayedFixture(t, "relayed-secrets")
	listed := call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{})
	for _, p := range listed.Profiles {
		if p.Name == "relayed" {
			p.EnvironmentSecrets = map[string]string{"LOGIN_TOKEN": "relayed-login"}
			call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: p})
		}
	}
	call(t, f.Clients.Secrets.SetSecret, &v1.SetSecretRequest{Name: "relayed-login", Value: []byte(value)})
	item := f.start(t, "Relayed with a login")
	startAgent(t, f.Fixture, item.Id)
	f.prompt(t, item.Id, "run command env")
	if env := lastAnswer(t, f.Fixture, item.Id); !strings.Contains(env, "LOGIN_TOKEN="+value) {
		t.Fatalf("the relayed agent's environment lacks the secret:\n%s", env)
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id})
	noValueIn(t, value, filepath.Join(f.DataRoot(), "secrets"), f.Root, f.slots)
}
