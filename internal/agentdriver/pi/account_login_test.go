package pi

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/agentdriver/loginfile"
)

// The account's login file becomes Pi's auth.json, in the agent directory
// the driver's environment names, and the variable does not reach Pi.
func TestLinkAccountLogin(t *testing.T) {
	root := t.TempDir()
	login := filepath.Join(root, "logins", "auth.json")
	if err := os.MkdirAll(filepath.Dir(login), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(login, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(root, "agent")
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	environment := map[string]string{loginfile.Variable: login}
	if err := linkAccountLogin(environment); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(agentDir, "auth.json")); err != nil || target != login {
		t.Fatalf("auth.json -> %q, %v", target, err)
	}
	if _, ok := environment[loginfile.Variable]; ok {
		t.Fatal("the login variable reaches Pi")
	}
	if err := linkAccountLogin(map[string]string{}); err != nil {
		t.Fatal(err)
	}
}
