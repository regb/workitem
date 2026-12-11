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
	if got := AccountSecretName("claude", "second", "box"); got != "acct-claude-second-box" {
		t.Fatal(got)
	}
	long := AccountSecretName("claude", strings.Repeat("n", 48), strings.Repeat("p", 64))
	other := AccountSecretName("claude", strings.Repeat("n", 48), strings.Repeat("p", 63)+"q")
	if len(long) > 64 || !ValidSecretName(long) || long == other {
		t.Fatalf("%q %q", long, other)
	}
}
