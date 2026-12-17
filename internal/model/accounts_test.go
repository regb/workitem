package model

import (
	"strings"
	"testing"
)

func TestAccountNames(t *testing.T) {
	for _, good := range []string{"claude/main", "claude/2", "open-ai/work-2"} {
		if _, _, err := ParseAccountID(good); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{"", "claude", "claude/", "/main", "Claude/main", "claude/Main", "claude/a/b", "claude/../x", "claude/-x", strings.Repeat("a", 33) + "/x", "claude/" + strings.Repeat("a", 49)} {
		if _, _, err := ParseAccountID(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// An account's secret name is a valid secret name, distinct per account
// and placement, shortened past 64 characters.
func TestAccountSecretNames(t *testing.T) {
	if got := AccountSecretName("claude", "second", "box", ""); got != "acct-claude-second-box" {
		t.Fatal(got)
	}
	if got := AccountSecretName("openai-api", "work", "box", "codex"); got != "acct-openai-api-work-box-codex" {
		t.Fatal(got)
	}
	long := AccountSecretName("claude", strings.Repeat("n", 48), strings.Repeat("p", 64), "")
	other := AccountSecretName("claude", strings.Repeat("n", 48), strings.Repeat("p", 63)+"q", "")
	if len(long) > 64 || !ValidSecretName(long) || long == other {
		t.Fatalf("%q %q", long, other)
	}
}

// Each harness finds its own sign-in on a placement, else the credential
// for every harness; one credential per placement and driver.
func TestCredentialForADriver(t *testing.T) {
	account := Account{Provider: "chatgpt", Name: "me", Credentials: []AccountCredential{
		{Placement: "local", Driver: "codex", Kind: CredentialNative},
		{Placement: "local", Driver: "pi", Kind: CredentialLogin},
		{Placement: "box", Kind: CredentialToken, Secret: "acct-chatgpt-me-box"},
	}}
	if err := account.Validate(); err != nil {
		t.Fatal(err)
	}
	if c, ok := account.CredentialFor("local", "pi"); !ok || c.Kind != CredentialLogin {
		t.Fatalf("pi on local = %+v", c)
	}
	if c, ok := account.CredentialFor("local", "codex"); !ok || c.Kind != CredentialNative {
		t.Fatalf("codex on local = %+v", c)
	}
	if c, ok := account.CredentialFor("box", "codex"); !ok || c.Kind != CredentialToken {
		t.Fatalf("codex on box = %+v", c)
	}
	if _, ok := account.CredentialFor("local", "claude"); ok {
		t.Fatal("claude found another harness's sign-in")
	}
	account.Credentials = append(account.Credentials, AccountCredential{Placement: "local", Driver: "pi", Kind: CredentialNative})
	if account.Validate() == nil {
		t.Fatal("two credentials for pi on local")
	}
}
