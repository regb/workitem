package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/secrets"
	"github.com/regb/workitem/internal/store"
	"github.com/regb/workitem/internal/testutil"
)

// accountApp is a test app whose item uses profile claude-second, which
// names account claude/second.
func accountApp(t *testing.T, seed byte) (*app.App, *store.Store, *fakeTmux, *[]string, *driverprotocol.LaunchRequest) {
	t.Helper()
	st := store.New(t.TempDir())
	application := newTestApp(st, newFakeGit(t))
	tmux := &fakeTmux{}
	application.Tmux = tmux
	application.Process = &fakeProcess{alive: map[int]bool{4321: true, os.Getpid(): true}}
	application.AgentRuntimeLauncher = &fakeRuntimeLauncher{pid: 4321}
	application.ConversationBackends["claude"] = fakeConversationBackend{}
	application.StaticAgentProfiles.Profiles = append(application.StaticAgentProfiles.Profiles, model.AgentProfile{Name: "claude-second", Driver: "claude", Config: map[string]any{}, Account: "claude/second"})
	application.StaticAccounts = model.Accounts{Accounts: []model.Account{{Provider: "claude", Name: "second"}}}
	application.SelfPath = "/test/wi"
	for _, driver := range []string{"claude", "pi"} {
		application.BundledDriverCommands[driver] = app.BundledDriverCommand{Path: application.SelfPath, Args: []string{"internal-driver", driver}}
	}
	application.Secrets = secrets.New(t.TempDir())
	driverEnv := &[]string{}
	launch := &driverprotocol.LaunchRequest{}
	application.RunAgentDriver = func(_ context.Context, _ string, _ []string, request driverprotocol.LaunchRequest, environment []string, onReady func(driverprotocol.Ready) error) error {
		*driverEnv, *launch = append([]string(nil), environment...), request
		return onReady(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version, Capabilities: driverprotocol.Capabilities{NativeTUI: true, Headless: true, Prompt: true}})
	}
	application.AgentRuntimeStateRoot = filepath.Join(t.TempDir(), "state")
	application.AgentRuntimeSocketRoot = filepath.Join(testutil.ShortTempDir(t), "runtime")
	application.Clock = fixedClock{testutil.Time()}
	sequenceIDs(t, application, testutil.ID(t, seed), testutil.ID(t, seed+1))
	return application, st, tmux, driverEnv, launch
}

// claimItem creates an item on profile claude-second with a claim on the
// local placement, or on the given one.
func claimItem(t *testing.T, application *app.App, st *store.Store, placement *model.Placement) model.Manifest {
	t.Helper()
	m := createItem(t, application, app.NewWorkItemOptions{Title: "Second account", Agent: "claude-second"})
	activateItem(t, application, m.ID)
	if _, err := application.EnsureWorkItemWorkspace(context.Background(), app.ResolveOptions{Selector: m.ID}); err != nil {
		t.Fatal(err)
	}
	m, err := st.LoadManifest(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if placement == nil {
		placement = &model.Placement{Profile: "local", Driver: "host", Kind: "host", Isolation: "none", CheckoutMode: "worktree", Reuse: "slot", State: "ready"}
	}
	m.Checkout.Claim.Placement = placement
	if err := st.SaveManifest(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return m
}

// An account's token reaches only the driver's environment, in TUI and
// headless alike, with a configuration directory of the account's own on
// the host; it fails the start, naming the command to run, while the
// account has no credential on the placement.
func TestAccountTokenReachesOnlyTheAgentsDriver(t *testing.T) {
	for i, mode := range []agent.Mode{agent.ModeTUI, agent.ModeHeadless} {
		t.Run(string(mode), func(t *testing.T) {
			const value = "sk-ant-oat01-account-test-value"
			application, st, tmux, driverEnv, launch := accountApp(t, byte(60+2*i))
			m := claimItem(t, application, st, nil)
			resolve := app.ResolveOptions{Selector: m.ID}

			_, err := application.EnsureAgentRuntime(context.Background(), resolve, mode)
			if !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "wi account login claude/second --place local") {
				t.Fatalf("start without a credential: %v", err)
			}
			if err := application.CheckAgentLogins(context.Background(), resolve); !errors.Is(err, apperr.Precondition) {
				t.Fatalf("check without a credential: %v", err)
			}
			application.StaticAccounts.Accounts[0].Credentials = []model.AccountCredential{{Placement: "local", Kind: model.CredentialToken, Secret: "acct-claude-second-local", Owned: true}}
			if _, err := application.EnsureAgentRuntime(context.Background(), resolve, mode); !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "secret acct-claude-second-local") || !strings.Contains(err.Error(), "wi account login claude/second --place local") {
				t.Fatalf("start without the token: %v", err)
			}
			if _, err := application.Secrets.Set("acct-claude-second-local", []byte(value+"\n")); err != nil {
				t.Fatal(err)
			}
			started, err := application.EnsureAgentRuntime(context.Background(), resolve, mode)
			if err != nil {
				t.Fatal(err)
			}
			if text := fmt.Sprint(tmux.launched, tmux.ensured, tmux.sessionEnvs, started); strings.Contains(text, value) {
				t.Fatalf("the token reached tmux or the start's result:\n%s", text)
			}
			if err := application.AgentExec(context.Background(), m.ID, started.Conversation.ID, started.Runtime.ID, mode); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(*driverEnv, "CLAUDE_CODE_OAUTH_TOKEN="+value) {
				t.Fatalf("the driver's environment lacks the token: %v", *driverEnv)
			}
			dir := application.AccountConfigDir("claude", "second", "claude")
			if !slices.Contains(*driverEnv, "CLAUDE_CONFIG_DIR="+dir) {
				t.Fatalf("the driver's environment lacks the account's configuration directory %s: %v", dir, *driverEnv)
			}
			if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Fatalf("account configuration directory: %v, %v", info, err)
			}
			if launch.Environment[agentdriver.ManagedConfigVariable] != "1" {
				t.Fatalf("the driver is not told the configuration directory is the account's: %v", launch.Environment)
			}
			if strings.Contains(fmt.Sprint(*launch), value) {
				t.Fatalf("the launch request carries the token: %+v", *launch)
			}
			saved, err := st.LoadManifest(m.ID)
			if err != nil {
				t.Fatal(err)
			}
			runtime, err := st.LoadAgentRuntime(m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if text := fmt.Sprint(saved, runtime); strings.Contains(text, value) {
				t.Fatalf("the manifest or the runtime record holds the token:\n%s", text)
			}
		})
	}
}

// Each kind of credential gives the agent what it says: a native one
// nothing, a configuration directory its path on the host only, and a token
// in an enclosing slot no host directory.
func TestAccountCredentialKinds(t *testing.T) {
	ctx := context.Background()
	application, st, _, driverEnv, launch := accountApp(t, 70)
	m := claimItem(t, application, st, nil)
	resolve := app.ResolveOptions{Selector: m.ID}
	account := &application.StaticAccounts.Accounts[0]

	account.Credentials = []model.AccountCredential{{Placement: "local", Kind: model.CredentialNative}}
	started, err := application.EnsureAgentRuntime(ctx, resolve, agent.ModeHeadless)
	if err != nil {
		t.Fatal(err)
	}
	if err := application.AgentExec(ctx, m.ID, started.Conversation.ID, started.Runtime.ID, agent.ModeHeadless); err != nil {
		t.Fatal(err)
	}
	if envValue(*driverEnv, "CLAUDE_CONFIG_DIR") != os.Getenv("CLAUDE_CONFIG_DIR") || envValue(*driverEnv, "CLAUDE_CODE_OAUTH_TOKEN") != os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") || launch.Environment[agentdriver.ManagedConfigVariable] != "" {
		t.Fatalf("a native credential changed the driver's environment: %v %v", *driverEnv, launch.Environment)
	}

	dir := t.TempDir()
	account.Credentials = []model.AccountCredential{{Placement: "local", Kind: model.CredentialConfigDir, ConfigDir: dir}}
	if err := application.AgentExec(ctx, m.ID, started.Conversation.ID, started.Runtime.ID, agent.ModeHeadless); err != nil {
		t.Fatal(err)
	}
	if envValue(*driverEnv, "CLAUDE_CONFIG_DIR") != dir || launch.Environment[agentdriver.ManagedConfigVariable] != "1" {
		t.Fatalf("configuration directory: %v %v", *driverEnv, launch.Environment)
	}

	// In an enclosing slot, a host directory means nothing: refused.
	saved, err := st.LoadManifest(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	saved.Checkout.Claim.Placement = &model.Placement{Profile: "box", Driver: "seatbelt", Kind: model.SandboxKind, Isolation: "process", CheckoutMode: "clone", Reuse: "none", State: "ready"}
	if err := st.SaveManifest(ctx, saved); err != nil {
		t.Fatal(err)
	}
	account.Credentials = []model.AccountCredential{{Placement: "box", Kind: model.CredentialConfigDir, ConfigDir: dir}}
	if err := application.CheckAgentLogins(ctx, resolve); !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "encloses") {
		t.Fatalf("configuration directory in an enclosing slot: %v", err)
	}
	// A credential on another placement does not serve this one.
	account.Credentials = []model.AccountCredential{{Placement: "local", Kind: model.CredentialNative}}
	if err := application.CheckAgentLogins(ctx, resolve); !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "wi account login claude/second --place box") {
		t.Fatalf("credential of another placement: %v", err)
	}
	// A missing account says how to add it.
	application.StaticAccounts.Accounts = nil
	if err := application.CheckAgentLogins(ctx, resolve); !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "wi account add claude/second") {
		t.Fatalf("missing account: %v", err)
	}
}

// A profile without an account starts as before, whatever accounts exist.
func TestProfileWithoutAccountIgnoresAccounts(t *testing.T) {
	application, st, _, driverEnv, _ := accountApp(t, 80)
	m := createItem(t, application, app.NewWorkItemOptions{Title: "Default login"})
	activateItem(t, application, m.ID)
	started, err := application.EnsureAgentRuntime(context.Background(), app.ResolveOptions{Selector: m.ID}, agent.ModeHeadless)
	if err != nil {
		t.Fatal(err)
	}
	if err := application.AgentExec(context.Background(), m.ID, started.Conversation.ID, started.Runtime.ID, agent.ModeHeadless); err != nil {
		t.Fatal(err)
	}
	if envValue(*driverEnv, "CLAUDE_CODE_OAUTH_TOKEN") != os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("driver environment: %v", *driverEnv)
	}
	_ = st
}
