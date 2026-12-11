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
	support, ok := agentdriver.AccountProvider("claude")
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
	openai, ok := agentdriver.AccountProvider("openai")
	if !ok || openai.Driver != "pi" || openai.TokenVariable != "OPENAI_API_KEY" || !openai.Accepts(agentdriver.KindToken) || openai.Accepts(agentdriver.KindLogin) || openai.QuotaProvider != "" {
		t.Fatalf("openai = %+v", openai)
	}
	// Pi on an Anthropic account takes an API key, never a subscription's
	// OAuth login.
	anthropic, ok := agentdriver.AccountProvider("anthropic-api")
	if !ok || anthropic.TokenVariable != "ANTHROPIC_API_KEY" || anthropic.Accepts(agentdriver.KindLogin) || anthropic.UsageProvider != "claude" {
		t.Fatalf("anthropic-api = %+v", anthropic)
	}
	chatgpt, ok := agentdriver.AccountProvider("chatgpt")
	if !ok || chatgpt.Driver != "pi" || !chatgpt.Accepts(agentdriver.KindLogin) || chatgpt.Accepts(agentdriver.KindToken) || chatgpt.LoginFile != "auth.json" || chatgpt.LoginProvider != "openai-codex" || chatgpt.UsageProvider != "codex" || !chatgpt.HostLogin {
		t.Fatalf("chatgpt = %+v", chatgpt)
	}
	agy, ok := agentdriver.AccountProvider("antigravity")
	if !ok || agy.Driver != "antigravity" || !agy.Accepts(agentdriver.KindLogin) || agy.HostLogin {
		t.Fatalf("antigravity = %+v", agy)
	}
	if _, ok := agentdriver.AccountProvider("anthropic"); ok {
		t.Fatal("no driver should take anthropic subscription accounts but claude's")
	}
	seen := map[string]bool{}
	for _, driver := range []string{"claude", "pi", "antigravity"} {
		for _, support := range agentdriver.Accounts(driver) {
			if seen[support.Provider] {
				t.Fatalf("provider %s is declared twice", support.Provider)
			}
			seen[support.Provider] = true
		}
	}
}
