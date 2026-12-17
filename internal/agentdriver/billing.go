package agentdriver

// OwnLoginProvider is who bills for a driver's own login, the one an agent
// uses without an account. A driver that uses several providers names each
// request's itself.
func OwnLoginProvider(driver string) string {
	switch driver {
	case "codex":
		return "chatgpt"
	default:
		return driver
	}
}

// piBilling is who bills for Pi's providers, where accounts name them
// otherwise than Pi does.
var piBilling = map[string]string{
	"openai-codex": "chatgpt",
	"anthropic":    "anthropic-api",
	"openai":       "openai-api",
	"google":       "gemini",
}

// BillingProvider is who bills for a request to a provider a driver named
// in its own terms, as accounts name it.
func BillingProvider(driver, provider string) string {
	if driver == "pi" && piBilling[provider] != "" {
		return piBilling[provider]
	}
	return provider
}

// IsMetered reports whether a provider bills each token, as for an API key,
// rather than a subscription.
func IsMetered(provider string) bool {
	found := false
	for _, support := range accountSupport {
		if support.Provider == provider {
			if support.QuotaProvider != "" {
				return false
			}
			found = true
		}
	}
	return found
}
