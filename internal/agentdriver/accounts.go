package agentdriver

// AccountSupport is what a driver declares about provider accounts: the
// provider whose accounts its agents use, the environment variable that
// carries an account's token, and the one that names a configuration
// directory of the account's own on the host.
type AccountSupport struct {
	Provider          string
	TokenVariable     string
	ConfigDirVariable string
}

// accountSupport is the drivers that support accounts. Claude reads a
// setup-token from CLAUDE_CODE_OAUTH_TOKEN and keeps its login, settings
// and sessions in CLAUDE_CONFIG_DIR, whose Keychain entry is its own.
// Codex's driver logs Codex in with an API key from CODEX_API_KEY, and
// takes the login (auth.json) and config.toml of a Codex home from
// CODEX_HOME, running Codex in an overlay home of the runtime's own.
var accountSupport = map[string]AccountSupport{
	"claude": {Provider: "claude", TokenVariable: "CLAUDE_CODE_OAUTH_TOKEN", ConfigDirVariable: "CLAUDE_CONFIG_DIR"},
	"codex":  {Provider: "codex", TokenVariable: "CODEX_API_KEY", ConfigDirVariable: "CODEX_HOME"},
}

// Accounts reports the account support a driver declares.
func Accounts(driver string) (AccountSupport, bool) {
	support, ok := accountSupport[driver]
	return support, ok
}

// AccountProvider reports whether some driver supports a provider's
// accounts, and its support.
func AccountProvider(provider string) (AccountSupport, bool) {
	for _, support := range accountSupport {
		if support.Provider == provider {
			return support, true
		}
	}
	return AccountSupport{}, false
}

// LoginVariable reports whether variable carries the login of some
// driver's agents, an account's token, and that driver's support.
func LoginVariable(variable string) (string, AccountSupport, bool) {
	for driver, support := range accountSupport {
		if support.TokenVariable == variable {
			return driver, support, true
		}
	}
	return "", AccountSupport{}, false
}

// ManagedConfigVariable tells a driver, in its launch environment, that
// the account's configuration directory is one wi prepares for it: wi
// owns it, or the user gave it to the account. The driver may then mark
// onboarding done and the workspace trusted in it, as in an enclosing slot.
const ManagedConfigVariable = "WI_ACCOUNT_CONFIG"
