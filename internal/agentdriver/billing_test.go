package agentdriver

import "testing"

func TestBillingProviders(t *testing.T) {
	for _, test := range []struct{ driver, provider, want string }{{"pi", "openai-codex", "chatgpt"}, {"pi", "anthropic", "anthropic-api"}, {"pi", "kimi", "kimi"}, {"claude", "", ""}, {"codex", "openai", "openai"}} {
		if got := BillingProvider(test.driver, test.provider); got != test.want {
			t.Errorf("%s %s: %s, want %s", test.driver, test.provider, got, test.want)
		}
	}
	for provider, want := range map[string]bool{"claude": false, "chatgpt": false, "antigravity": false, "anthropic-api": true, "openai-api": true, "gemini": true, "unknown": false} {
		if IsMetered(provider) != want {
			t.Errorf("%s: metered %v", provider, !want)
		}
	}
}
