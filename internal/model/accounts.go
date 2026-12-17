package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Account is what pays for agents: a subscription, such as claude/second or
// chatgpt/me, or an API key, such as openai-api/work. Its provider names
// who bills, never the harness: Codex and Pi agents both use a chatgpt
// account, and share its quota. Agent profiles name the account they use;
// its credentials say how each harness is proven on each placement
// profile. An account holds no credential value: a token is a stored
// secret it names.
type Account struct {
	Provider  string    `json:"provider"`
	Name      string    `json:"name"`
	Label     string    `json:"label,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Credentials has at most one entry per placement profile and driver.
	Credentials []AccountCredential `json:"credentials,omitempty"`
}

// Credential kinds: how an account is proven on one placement.
const (
	// CredentialNative is whatever login the agent finds where it runs: on
	// the host, the user's own (Claude's ~/.claude).
	CredentialNative = "native"
	// CredentialToken is a stored secret given to the agent in its driver's
	// credential variable, such as a Claude setup-token.
	CredentialToken = "token"
	// CredentialConfigDir is a host directory the user logged in with, given
	// to the agent in its driver's configuration directory variable. It is
	// for placements that run on the host without isolation.
	CredentialConfigDir = "config_dir"
	// CredentialLogin is a writable directory wi keeps on the daemon's host
	// for the account on one placement, holding the driver's login file:
	// every agent of the placement shares it, and the driver's own lock
	// orders their refreshes (Pi's auth.json).
	CredentialLogin = "login"
)

// AccountCredential is how an account is proven on one placement profile,
// to one driver's agents. Driver is empty when it serves every driver that
// uses the account: always for a provider only one driver uses, and for an
// API key, which any harness takes. A sign-in is one harness's own.
type AccountCredential struct {
	Placement string `json:"placement"`
	Driver    string `json:"driver,omitempty"`
	Kind      string `json:"kind"`
	// Secret names the stored secret of a token credential.
	Secret string `json:"secret,omitempty"`
	// Owned says the secret was stored through the account, which removes
	// it with the credential.
	Owned bool `json:"owned,omitempty"`
	// ConfigDir is a config_dir credential's directory.
	ConfigDir string    `json:"config_dir,omitempty"`
	SetAt     time.Time `json:"set_at"`
}

// Accounts is every account, kept by the daemon. Revision fences a change
// made from an older read.
type Accounts struct {
	Revision uint64    `json:"revision"`
	Accounts []Account `json:"accounts"`
}

// MaxAccounts bounds the accounts an installation keeps: a safety bound,
// not a policy.
const MaxAccounts = 256

// MaxAccountCredentials bounds the credentials of one account.
const MaxAccountCredentials = 64

var (
	accountProvider  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	accountName      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	credentialDriver = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
)

// ID is the account's name with its provider, such as claude/second.
func (a Account) ID() string { return a.Provider + "/" + a.Name }

// ParseAccountID splits PROVIDER/NAME and checks both parts.
func ParseAccountID(id string) (string, string, error) {
	provider, name, ok := strings.Cut(id, "/")
	if !ok || !accountProvider.MatchString(provider) || !accountName.MatchString(name) {
		return "", "", fmt.Errorf("account %q must be PROVIDER/NAME: a provider of lowercase letters, digits and '-', starting with a letter, and a name of lowercase letters, digits and '-', at most 48", id)
	}
	return provider, name, nil
}

// Find returns the account named PROVIDER/NAME.
func (a Accounts) Find(id string) (Account, bool) {
	at := slices.IndexFunc(a.Accounts, func(account Account) bool { return account.ID() == id })
	if at < 0 {
		return Account{}, false
	}
	return a.Accounts[at], true
}

// Credential returns the account's credential on a placement profile for
// a driver, exactly: an empty driver is the one for every driver.
func (a Account) Credential(placement, driver string) (AccountCredential, bool) {
	at := slices.IndexFunc(a.Credentials, func(c AccountCredential) bool { return c.Placement == placement && c.Driver == driver })
	if at < 0 {
		return AccountCredential{}, false
	}
	return a.Credentials[at], true
}

// CredentialFor returns the credential a driver's agents use on a
// placement profile: the driver's own, else the one for every driver.
func (a Account) CredentialFor(placement, driver string) (AccountCredential, bool) {
	if c, ok := a.Credential(placement, driver); ok {
		return c, true
	}
	return a.Credential(placement, "")
}

// Validate checks an account on its own.
func (a Account) Validate() error {
	if _, _, err := ParseAccountID(a.ID()); err != nil {
		return err
	}
	if len([]rune(a.Label)) > 80 || strings.ContainsAny(a.Label, "\r\n\x00") {
		return fmt.Errorf("account %s label must be one line of at most 80 characters", a.ID())
	}
	if len(a.Credentials) > MaxAccountCredentials {
		return fmt.Errorf("account %s has more than %d credentials", a.ID(), MaxAccountCredentials)
	}
	seen := map[string]bool{}
	for _, c := range a.Credentials {
		if seen[c.Placement+"/"+c.Driver] {
			return fmt.Errorf("account %s has two credentials on placement %s for %s", a.ID(), c.Placement, c.Driver)
		}
		seen[c.Placement+"/"+c.Driver] = true
		if err := c.Validate(); err != nil {
			return fmt.Errorf("account %s: %w", a.ID(), err)
		}
	}
	return nil
}

// Validate checks a credential's shape: a placement profile's name and the
// fields its kind uses, and only those.
func (c AccountCredential) Validate() error {
	if !ValidPlacementProfileName(c.Placement) {
		return fmt.Errorf("invalid placement profile name %q", c.Placement)
	}
	if c.Driver != "" && !credentialDriver.MatchString(c.Driver) {
		return fmt.Errorf("invalid driver name %q", c.Driver)
	}
	switch c.Kind {
	case CredentialNative:
		if c.Secret != "" || c.ConfigDir != "" || c.Owned {
			return fmt.Errorf("a native credential names no secret or directory")
		}
	case CredentialToken:
		if !ValidSecretName(c.Secret) {
			return fmt.Errorf("invalid secret name %q", c.Secret)
		}
		if c.ConfigDir != "" {
			return fmt.Errorf("a token credential names no directory")
		}
	case CredentialLogin:
		if c.Secret != "" || c.ConfigDir != "" || c.Owned {
			return fmt.Errorf("a login credential names no secret or directory: wi keeps its directory")
		}
	case CredentialConfigDir:
		if !filepath.IsAbs(c.ConfigDir) || filepath.Clean(c.ConfigDir) != c.ConfigDir || c.ConfigDir == "/" || len(c.ConfigDir) > 1024 || strings.ContainsAny(c.ConfigDir, "\r\n\x00") {
			return fmt.Errorf("a configuration directory must be a clean absolute path other than /")
		}
		if c.Secret != "" || c.Owned {
			return fmt.Errorf("a configuration directory credential names no secret")
		}
	default:
		return fmt.Errorf("credential kind %q must be native, token, config_dir or login", c.Kind)
	}
	return nil
}

// AccountSecretName is the name of the secret an account's token is stored
// under for a placement: acct-PROVIDER-NAME-PLACEMENT, with -DRIVER for a
// token one driver's own, shortened with a digest past the 64 characters
// a secret's name may have.
func AccountSecretName(provider, name, placement, driver string) string {
	full := "acct-" + provider + "-" + name + "-" + placement
	key := provider + "/" + name + "@" + placement
	if driver != "" {
		full += "-" + driver
		key += "/" + driver
	}
	if len(full) <= 64 {
		return full
	}
	digest := sha256.Sum256([]byte(key))
	return full[:55] + "-" + hex.EncodeToString(digest[:])[:8]
}
