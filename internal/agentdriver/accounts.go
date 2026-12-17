package agentdriver

import (
	"slices"
	"sort"
)

// Credential kinds a provider may accept; they are model.Credential*.
const (
	KindNative    = "native"
	KindToken     = "token"
	KindConfigDir = "config_dir"
	KindLogin     = "login"
)

// AccountSupport is what a driver declares about one provider's accounts.
// A provider is who bills for the agents (a subscription or an API key),
// never the harness: several drivers may use one provider's accounts, as
// Codex and Pi a ChatGPT subscription, each with logins of its own. It says
// the credential kinds it accepts, the environment variable that carries an
// account's token, the one that names a configuration directory of the
// account's own on the host, and the file a login directory holds.
type AccountSupport struct {
	// Driver is the agent driver whose agents use the provider's accounts.
	Driver string
	// Provider is the accounts' provider, the PROVIDER of PROVIDER/NAME:
	// who bills for them.
	Provider string
	// Kinds are the credential kinds the driver accepts for the provider.
	Kinds []string
	// TokenVariable carries a token credential's value.
	TokenVariable string
	// ConfigDirVariable names a configuration directory of the account's
	// own, on placements without isolation: a config_dir credential's, or
	// one wi keeps for a token or a login, so that the user's own login
	// never answers for the account.
	ConfigDirVariable string
	// LoginFile is the file a login credential's directory holds: the
	// driver's own login file, which every slot of the placement shares.
	LoginFile string
	// LoginProvider is the entry a login file must hold, if it is a JSON
	// object of logins by the agent's own provider names (Pi's auth.json).
	LoginProvider string
	// LoginCommand is the command that signs in, with the driver's
	// configuration directory variable naming where it saves the login.
	LoginCommand []string
	// UsageProvider is the provider an agent names when it hits the
	// account's limit, so that the item's usage blocker waits on the
	// account.
	UsageProvider string
	// QuotaProvider is the usage plugin's provider that checks the
	// account's quota; empty means it has no subscription quota to check,
	// as an API key.
	QuotaProvider string
	// Host says the provider's login kinds work on placements without
	// isolation. agy has no configuration directory variable and keeps a
	// sign-in in the macOS keyring under one name, so its logins are for
	// enclosed placements only.
	HostLogin bool
}

// Accepts reports whether the provider accepts a credential kind.
func (s AccountSupport) Accepts(kind string) bool { return slices.Contains(s.Kinds, kind) }

// AccountLoginVariable names, in a driver's launch environment, the login
// file of the item's account on its placement: a path the driver links or
// copies the agent's own login file to. It is never a credential's value.
const AccountLoginVariable = "WI_ACCOUNT_LOGIN"

// piToken is a Pi provider whose accounts are API keys, read by Pi from an
// environment variable.
func piToken(provider, variable, usage string) AccountSupport {
	return AccountSupport{Driver: "pi", Provider: provider, Kinds: []string{KindNative, KindToken}, TokenVariable: variable, ConfigDirVariable: "PI_CODING_AGENT_DIR", UsageProvider: usage, HostLogin: true}
}

// accountSupport is every provider some driver supports accounts of, by
// driver. A provider names who bills, so it is the same whichever harness
// uses it: chatgpt is a ChatGPT subscription, for Codex and Pi alike, and
// openai-api an OpenAI API key.
//
// Claude reads a setup-token from CLAUDE_CODE_OAUTH_TOKEN and keeps its
// login, settings and sessions in CLAUDE_CONFIG_DIR, whose Keychain entry
// is its own.
//
// Codex's driver logs Codex in with an API key from CODEX_API_KEY, and
// takes the login (auth.json) and config.toml of a Codex home from
// CODEX_HOME, running Codex in an overlay home of the runtime's own. A
// ChatGPT sign-in is a Codex home's (native or a configuration directory);
// an API key is openai-api's.
//
// Pi names the provider of a limit as Pi does, but anthropic as claude and
// openai-codex as codex. Pi reads API keys from provider variables and keeps every login in
// auth.json in its agent directory (PI_CODING_AGENT_DIR), which it locks
// for an OAuth refresh: a login directory's auth.json is shared by every
// agent of the placement. Anthropic's terms forbid third-party apps using a
// Claude subscription, so Pi's Anthropic accounts are API keys only
// (anthropic-api); ANTHROPIC_API_KEY is the variable Pi reads last, after
// the OAuth ones, which wi never sets.
//
// Codex and Pi cannot share one ChatGPT login: their files differ, and a
// refresh rotates the refresh token, so a copy one of them refreshed is
// spent for the other. Each signs in on its own, under one account whose
// quota they share.
//
// Antigravity (agy) keeps its Google sign-in in
// ~/.gemini/antigravity-cli/antigravity-oauth-token, without a lock; Google
// does not rotate its refresh token, so each slot gets a copy.
var accountSupport = []AccountSupport{
	{Driver: "claude", Provider: "claude", Kinds: []string{KindNative, KindToken, KindConfigDir}, TokenVariable: "CLAUDE_CODE_OAUTH_TOKEN", ConfigDirVariable: "CLAUDE_CONFIG_DIR", UsageProvider: "claude", QuotaProvider: "claude", HostLogin: true},
	{Driver: "codex", Provider: "chatgpt", Kinds: []string{KindNative, KindConfigDir}, ConfigDirVariable: "CODEX_HOME", UsageProvider: "codex", QuotaProvider: "codex", HostLogin: true},
	{Driver: "codex", Provider: "openai-api", Kinds: []string{KindNative, KindToken, KindConfigDir}, TokenVariable: "CODEX_API_KEY", ConfigDirVariable: "CODEX_HOME", UsageProvider: "codex", HostLogin: true},
	piToken("openai-api", "OPENAI_API_KEY", "openai"),
	piToken("anthropic-api", "ANTHROPIC_API_KEY", "claude"),
	piToken("gemini", "GEMINI_API_KEY", "google"),
	piToken("openrouter", "OPENROUTER_API_KEY", "openrouter"),
	piToken("xai", "XAI_API_KEY", "xai"),
	piToken("groq", "GROQ_API_KEY", "groq"),
	piToken("mistral", "MISTRAL_API_KEY", "mistral"),
	piToken("deepseek", "DEEPSEEK_API_KEY", "deepseek"),
	{Driver: "pi", Provider: "chatgpt", Kinds: []string{KindNative, KindLogin}, ConfigDirVariable: "PI_CODING_AGENT_DIR", LoginFile: "auth.json", LoginProvider: "openai-codex", LoginCommand: []string{"pi", "auth", "login", "openai-codex", "--no-browser"}, UsageProvider: "codex", QuotaProvider: "codex", HostLogin: true},
	{Driver: "antigravity", Provider: "antigravity", Kinds: []string{KindNative, KindLogin}, LoginFile: "antigravity-oauth-token", UsageProvider: "antigravity", QuotaProvider: "antigravity"},
}

// Accounts reports the providers a driver supports accounts of.
func Accounts(driver string) []AccountSupport {
	out := []AccountSupport{}
	for _, support := range accountSupport {
		if support.Driver == driver {
			out = append(out, support)
		}
	}
	return out
}

// ProviderDrivers reports each driver's support of a provider's accounts:
// none when no driver supports it, several when several harnesses bill to
// it, as Codex and Pi to chatgpt.
func ProviderDrivers(provider string) []AccountSupport {
	out := []AccountSupport{}
	for _, support := range accountSupport {
		if support.Provider == provider {
			out = append(out, support)
		}
	}
	return out
}

// AccountSupportFor reports a driver's support of a provider's accounts.
func AccountSupportFor(driver, provider string) (AccountSupport, bool) {
	at := slices.IndexFunc(accountSupport, func(s AccountSupport) bool { return s.Driver == driver && s.Provider == provider })
	if at < 0 {
		return AccountSupport{}, false
	}
	return accountSupport[at], true
}

// SharedProvider reports whether more than one driver uses the provider's
// accounts: their credentials then say which driver they are for, and
// the directories wi keeps for them are each driver's own.
func SharedProvider(provider string) bool { return len(ProviderDrivers(provider)) > 1 }

// ProviderDriverNames names the drivers that use a provider's accounts.
func ProviderDriverNames(provider string) []string {
	names := []string{}
	for _, support := range ProviderDrivers(provider) {
		names = append(names, support.Driver)
	}
	return names
}

// DriverProviders names the providers a driver supports accounts of, sorted.
func DriverProviders(driver string) []string {
	names := []string{}
	for _, support := range Accounts(driver) {
		names = append(names, support.Provider)
	}
	sort.Strings(names)
	return names
}

// LoginVariable reports whether variable carries the login of some
// driver's agents, an account's token, and that driver's support.
func LoginVariable(variable string) (string, AccountSupport, bool) {
	for _, support := range accountSupport {
		if support.TokenVariable != "" && support.TokenVariable == variable {
			return support.Driver, support, true
		}
	}
	return "", AccountSupport{}, false
}

// ManagedConfigVariable tells a driver, in its launch environment, that
// the account's configuration directory is one wi prepares for it: wi
// owns it, or the user gave it to the account. The driver may then mark
// onboarding done and the workspace trusted in it, as in an enclosing slot.
const ManagedConfigVariable = "WI_ACCOUNT_CONFIG"
