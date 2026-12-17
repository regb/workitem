package agentdriver_test

import (
	"testing"

	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/agentdriver/claude"
	"github.com/regb/workitem/internal/agentdriver/loginfile"
)

func TestClaudeReadsTheManagedConfigVariable(t *testing.T) {
	if agentdriver.ManagedConfigVariable != claude.AccountConfigVariable {
		t.Fatalf("wi sets %s, and the Claude driver reads %s", agentdriver.ManagedConfigVariable, claude.AccountConfigVariable)
	}
	support, ok := agentdriver.AccountSupportFor("claude", "claude")
	if !ok || support.Driver != "claude" || support.TokenVariable != "CLAUDE_CODE_OAUTH_TOKEN" || support.ConfigDirVariable != "CLAUDE_CONFIG_DIR" || support.Accepts(agentdriver.KindLogin) {
		t.Fatalf("claude account support = %+v, %v", support, ok)
	}
}

func TestDriversReadTheLoginVariable(t *testing.T) {
	if agentdriver.AccountLoginVariable != loginfile.Variable {
		t.Fatalf("wi sets %s, and the drivers read %s", agentdriver.AccountLoginVariable, loginfile.Variable)
	}
}

func TestPiAccounts(t *testing.T) {
	if got := agentdriver.DriverProviders("pi"); len(got) < 3 {
		t.Fatalf("pi providers = %v", got)
	}
	openai, ok := agentdriver.AccountSupportFor("pi", "openai-api")
	if !ok || openai.TokenVariable != "OPENAI_API_KEY" || !openai.Accepts(agentdriver.KindToken) || openai.Accepts(agentdriver.KindLogin) || openai.QuotaProvider != "" {
		t.Fatalf("openai-api = %+v", openai)
	}
	// Pi on an Anthropic account takes an API key, never a subscription's
	// OAuth login.
	anthropic, ok := agentdriver.AccountSupportFor("pi", "anthropic-api")
	if !ok || anthropic.TokenVariable != "ANTHROPIC_API_KEY" || anthropic.Accepts(agentdriver.KindLogin) || anthropic.UsageProvider != "claude" {
		t.Fatalf("anthropic-api = %+v", anthropic)
	}
	chatgpt, ok := agentdriver.AccountSupportFor("pi", "chatgpt")
	if !ok || !chatgpt.Accepts(agentdriver.KindLogin) || chatgpt.Accepts(agentdriver.KindToken) || chatgpt.LoginFile != "auth.json" || chatgpt.LoginProvider != "openai-codex" || chatgpt.UsageProvider != "codex" || !chatgpt.HostLogin {
		t.Fatalf("chatgpt = %+v", chatgpt)
	}
	agy, ok := agentdriver.AccountSupportFor("antigravity", "antigravity")
	if !ok || !agy.Accepts(agentdriver.KindLogin) || agy.HostLogin {
		t.Fatalf("antigravity = %+v", agy)
	}
	if len(agentdriver.ProviderDrivers("anthropic")) != 0 {
		t.Fatal("no driver should take anthropic subscription accounts but claude's")
	}
}

// A provider names who bills, never the harness: a ChatGPT subscription is
// chatgpt for Codex and Pi alike, and an OpenAI API key openai-api, and no
// provider is named after a harness that bills through another.
func TestProvidersNameWhoBills(t *testing.T) {
	if got := agentdriver.ProviderDriverNames("chatgpt"); len(got) != 2 || got[0] != "codex" || got[1] != "pi" || !agentdriver.SharedProvider("chatgpt") {
		t.Fatalf("chatgpt drivers = %v", got)
	}
	codex, ok := agentdriver.AccountSupportFor("codex", "chatgpt")
	if !ok || codex.Accepts(agentdriver.KindToken) || codex.ConfigDirVariable != "CODEX_HOME" || codex.QuotaProvider != "codex" {
		t.Fatalf("codex chatgpt = %+v", codex)
	}
	pi, _ := agentdriver.AccountSupportFor("pi", "chatgpt")
	if pi.QuotaProvider != codex.QuotaProvider || pi.UsageProvider != codex.UsageProvider {
		t.Fatalf("codex and pi read different quotas of one subscription: %+v %+v", codex, pi)
	}
	key, ok := agentdriver.AccountSupportFor("codex", "openai-api")
	if !ok || key.TokenVariable != "CODEX_API_KEY" || key.QuotaProvider != "" {
		t.Fatalf("codex openai-api = %+v", key)
	}
	for _, gone := range []string{"codex", "openai"} {
		if len(agentdriver.ProviderDrivers(gone)) != 0 {
			t.Fatalf("provider %s names a harness or is ambiguous", gone)
		}
	}
	seen := map[string]bool{}
	for _, driver := range []string{"claude", "codex", "pi", "antigravity"} {
		for _, support := range agentdriver.Accounts(driver) {
			if seen[driver+"/"+support.Provider] {
				t.Fatalf("driver %s declares provider %s twice", driver, support.Provider)
			}
			seen[driver+"/"+support.Provider] = true
		}
	}
}
