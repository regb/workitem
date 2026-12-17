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

	"github.com/regb/workitem/internal/accountlogin"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
)

// piAccountItem is an item on a Pi profile that names account.
func piAccountItem(t *testing.T, seed byte, account string) (*app.App, model.Manifest, *[]string, func() map[string]string) {
	t.Helper()
	application, st, _, driverEnv, launch := accountApp(t, seed)
	application.ConversationBackends["pi"] = fakeConversationBackend{}
	provider, name, _ := strings.Cut(account, "/")
	application.StaticAgentProfiles.Profiles = append(application.StaticAgentProfiles.Profiles, model.AgentProfile{Name: "pi-account", Driver: "pi", Config: map[string]any{}, Account: account})
	application.StaticAccounts.Accounts = append(application.StaticAccounts.Accounts, model.Account{Provider: provider, Name: name})
	m := createItem(t, application, app.NewWorkItemOptions{Title: "Pi account", Agent: "pi-account"})
	activateItem(t, application, m.ID)
	if _, err := application.EnsureWorkItemWorkspace(context.Background(), app.ResolveOptions{Selector: m.ID}); err != nil {
		t.Fatal(err)
	}
	m, err := st.LoadManifest(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	m.Checkout.Claim.Placement = &model.Placement{Profile: "local", Driver: "host", Kind: "host", Isolation: "none", CheckoutMode: "worktree", Reuse: "slot", State: "ready"}
	if err := st.SaveManifest(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return application, m, driverEnv, func() map[string]string { return launch.Environment }
}

func setCredential(application *app.App, account string, credential model.AccountCredential) {
	for i := range application.StaticAccounts.Accounts {
		if application.StaticAccounts.Accounts[i].ID() == account {
			application.StaticAccounts.Accounts[i].Credentials = []model.AccountCredential{credential}
		}
	}
}

// A Pi API-key account gives Pi its provider's variable and, on the host,
// an agent directory of the account's own, in TUI and headless alike.
func TestPiAPIKeyAccount(t *testing.T) {
	for i, mode := range []agent.Mode{agent.ModeTUI, agent.ModeHeadless} {
		t.Run(string(mode), func(t *testing.T) {
			const value = "sk-proj-pi-account-test-value"
			ctx := context.Background()
			application, m, driverEnv, launch := piAccountItem(t, byte(110+2*i), "openai-api/api")
			resolve := app.ResolveOptions{Selector: m.ID}
			setCredential(application, "openai-api/api", model.AccountCredential{Placement: "local", Kind: model.CredentialToken, Secret: "acct-openai-api-api-local", Owned: true})
			if err := application.CheckAgentLogins(ctx, resolve); !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "wi account login openai-api/api --place local") {
				t.Fatalf("start without the key: %v", err)
			}
			if _, err := application.Secrets.Set("acct-openai-api-api-local", []byte(value)); err != nil {
				t.Fatal(err)
			}
			started, err := application.EnsureAgentRuntime(ctx, resolve, mode)
			if err != nil {
				t.Fatal(err)
			}
			if err := application.AgentExec(ctx, m.ID, started.Conversation.ID, started.Runtime.ID, mode); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(*driverEnv, "OPENAI_API_KEY="+value) {
				t.Fatalf("the driver's environment lacks the key")
			}
			if dir := application.AccountConfigDir("openai-api", "api", "pi"); envValue(*driverEnv, "PI_CODING_AGENT_DIR") != dir {
				t.Fatalf("Pi's agent directory = %q, want the account's %s", envValue(*driverEnv, "PI_CODING_AGENT_DIR"), dir)
			}
			if strings.Contains(fmt.Sprint(launch()), value) {
				t.Fatal("the launch request carries the key")
			}
		})
	}
}

// A ChatGPT account's login is a directory wi keeps per placement: the
// driver is told its file's path, never its content, and the start fails
// until the account has signed in there.
func TestPiLoginAccount(t *testing.T) {
	for i, mode := range []agent.Mode{agent.ModeTUI, agent.ModeHeadless} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := context.Background()
			application, m, driverEnv, launch := piAccountItem(t, byte(120+2*i), "chatgpt/work")
			resolve := app.ResolveOptions{Selector: m.ID}
			setCredential(application, "chatgpt/work", model.AccountCredential{Placement: "local", Driver: "pi", Kind: model.CredentialLogin})
			if err := application.CheckAgentLogins(ctx, resolve); !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "wi account login chatgpt/work --place local --driver pi --login") {
				t.Fatalf("start before signing in: %v", err)
			}
			support, _ := agentdriver.AccountSupportFor("pi", "chatgpt")
			dir := application.AccountLoginDir("local", "chatgpt", "work", "pi")
			if dir == "" || !strings.HasPrefix(dir, application.AccountLoginRoot("local")+string(filepath.Separator)) {
				t.Fatalf("login directory %q is not under the placement's login root", dir)
			}
			const refresh = "rt-login-account-test-value"
			if err := accountlogin.Write(dir, support, []byte(`{"openai-codex":{"type":"oauth","refresh":"`+refresh+`","access":"a","expires":1}}`)); err != nil {
				t.Fatal(err)
			}
			started, err := application.EnsureAgentRuntime(ctx, resolve, mode)
			if err != nil {
				t.Fatal(err)
			}
			if err := application.AgentExec(ctx, m.ID, started.Conversation.ID, started.Runtime.ID, mode); err != nil {
				t.Fatal(err)
			}
			if got := launch()[agentdriver.AccountLoginVariable]; got != filepath.Join(dir, "auth.json") {
				t.Fatalf("login file = %q", got)
			}
			if envValue(*driverEnv, "PI_CODING_AGENT_DIR") != application.AccountConfigDir("chatgpt", "work", "pi") {
				t.Fatalf("Pi's agent directory is not the account's: %q", envValue(*driverEnv, "PI_CODING_AGENT_DIR"))
			}
			if strings.Contains(fmt.Sprint(launch(), *driverEnv, started), refresh) {
				t.Fatal("the login's content reached the driver's launch or the start's result")
			}
		})
	}
}

// An agy login is a copy for an enclosed slot; on the host, agy keeps a
// login of the user's own, so it is refused there. A kind the provider
// does not take is refused too.
func TestLoginKindsByProvider(t *testing.T) {
	ctx := context.Background()
	application, m, _, _ := piAccountItem(t, 130, "openai-api/api")
	resolve := app.ResolveOptions{Selector: m.ID}
	setCredential(application, "openai-api/api", model.AccountCredential{Placement: "local", Driver: "pi", Kind: model.CredentialLogin})
	if err := application.CheckAgentLogins(ctx, resolve); !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "do not take") {
		t.Fatalf("login for an API-key provider: %v", err)
	}
	// A Pi profile cannot name a Claude account.
	application.StaticAgentProfiles.Profiles[len(application.StaticAgentProfiles.Profiles)-1].Account = "claude/second"
	if err := application.CheckAgentLogins(ctx, resolve); !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "uses accounts of") {
		t.Fatalf("pi on a claude account: %v", err)
	}
}

// A relayed slot mounts only its item's account's login directory: never
// the placement's login root, nor another account's login, so an agent on
// one account cannot read or refresh another's. A profile without an
// account, or an account whose credential is no login, mounts nothing.
func TestSlotMountsOnlyItsAccountsLogin(t *testing.T) {
	ctx := context.Background()
	application, m, _, _ := piAccountItem(t, 140, "chatgpt/a")
	application.StaticAccounts.Accounts = append(application.StaticAccounts.Accounts, model.Account{Provider: "chatgpt", Name: "b"}, model.Account{Provider: "openai", Name: "api"})
	setCredential(application, "chatgpt/a", model.AccountCredential{Placement: "local", Driver: "pi", Kind: model.CredentialLogin})
	setCredential(application, "chatgpt/b", model.AccountCredential{Placement: "local", Driver: "pi", Kind: model.CredentialLogin})
	setCredential(application, "openai-api/api", model.AccountCredential{Placement: "local", Kind: model.CredentialToken, Secret: "acct-openai-api-api-local", Owned: true})

	mounts, err := application.SlotLoginMounts(ctx, m)
	own := application.AccountLoginDir("local", "chatgpt", "a", "pi")
	if err != nil || len(mounts) != 1 || mounts[0].Path != own || mounts[0].ReadOnly {
		t.Fatalf("slot mounts = %v, %v; want only %s", mounts, err, own)
	}
	other := application.AccountLoginDir("local", "chatgpt", "b", "pi")
	for _, mount := range mounts {
		if mount.Path == application.AccountLoginRoot("local") || strings.HasPrefix(other, mount.Path+string(filepath.Separator)) || mount.Path == other {
			t.Fatalf("the slot of an item on chatgpt/a reaches chatgpt/b's login through %s", mount.Path)
		}
	}
	if info, err := os.Stat(own); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("login directory: %v, %v", info, err)
	}

	// An account with a token on the placement, and no account at all,
	// mount nothing.
	profiles := application.StaticAgentProfiles.Profiles
	profiles[len(profiles)-1].Account = "openai-api/api"
	if mounts, err := application.SlotLoginMounts(ctx, m); err != nil || len(mounts) != 0 {
		t.Fatalf("token account mounts = %v, %v", mounts, err)
	}
	profiles[len(profiles)-1].Account = ""
	if mounts, err := application.SlotLoginMounts(ctx, m); err != nil || len(mounts) != 0 {
		t.Fatalf("no account mounts = %v, %v", mounts, err)
	}
}
