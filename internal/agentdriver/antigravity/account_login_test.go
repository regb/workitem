package antigravity

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/agentdriver/loginfile"
)

// The account's sign-in is copied into agy's own file in the slot's home,
// and a copy with the same refresh token, whose access token agy may have
// renewed, is kept.
func TestCopyAccountLogin(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	login := filepath.Join(root, "logins", "antigravity-oauth-token")
	if err := os.MkdirAll(filepath.Dir(login), 0o700); err != nil {
		t.Fatal(err)
	}
	shared := `{"token":{"access_token":"old","refresh_token":"r1"}}`
	if err := os.WriteFile(login, []byte(shared), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyAccountLogin(map[string]string{loginfile.Variable: login}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	if data, _ := os.ReadFile(path); string(data) != shared {
		t.Fatalf("copy = %s", data)
	}
	renewed := `{"token":{"access_token":"new","refresh_token":"r1"}}`
	if err := os.WriteFile(path, []byte(renewed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyAccountLogin(map[string]string{loginfile.Variable: login}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != renewed {
		t.Fatalf("a renewed copy was replaced: %s", data)
	}
	if err := os.WriteFile(login, []byte(`{"token":{"access_token":"x","refresh_token":"r2"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyAccountLogin(map[string]string{loginfile.Variable: login}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) == renewed {
		t.Fatal("a new sign-in did not replace the copy")
	}
}
