package loginfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLink(t *testing.T) {
	root := t.TempDir()
	login := filepath.Join(root, "logins", "auth.json")
	agentDir := filepath.Join(root, "agent")
	target := filepath.Join(agentDir, "auth.json")

	if err := Link(filepath.Join(root, "absent", "auth.json"), target); err == nil || !strings.Contains(err.Error(), "release the item's workspace") {
		t.Fatalf("unreachable login directory: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(login), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Link(login, target); err == nil || !strings.Contains(err.Error(), "--login") {
		t.Fatalf("no login yet: %v", err)
	}
	if err := os.WriteFile(login, []byte(`{"x":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The slot's own login file is kept aside, never removed.
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("own"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Link(login, target); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(target); err != nil || got != login {
		t.Fatalf("link = %q, %v", got, err)
	}
	entries, _ := os.ReadDir(agentDir)
	kept := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "auth.json.wi-replaced-") {
			data, _ := os.ReadFile(filepath.Join(agentDir, entry.Name()))
			kept = string(data) == "own"
		}
	}
	if !kept {
		t.Fatalf("the slot's own file was not kept: %v", entries)
	}
	// Writes through the link reach the shared file; linking again is a
	// no-op.
	if err := os.WriteFile(target, []byte(`{"x":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(login); string(data) != `{"x":2}` {
		t.Fatalf("shared file = %s", data)
	}
	if err := Link(login, target); err != nil {
		t.Fatal(err)
	}
	if err := Link("relative/auth.json", target); err == nil {
		t.Fatal("a relative login file was accepted")
	}
}

func TestCopy(t *testing.T) {
	root := t.TempDir()
	login := filepath.Join(root, "logins", "token")
	target := filepath.Join(root, "home", ".gemini", "antigravity-cli", "token")
	if err := os.MkdirAll(filepath.Dir(login), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(login, []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	keep := func(current, shared []byte) bool { return strings.HasPrefix(string(current), "fresh") }
	if err := Copy(login, target, keep); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != "shared" {
		t.Fatalf("copy = %s", data)
	}
	if info, _ := os.Stat(target); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode())
	}
	if err := os.WriteFile(target, []byte("fresh copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Copy(login, target, keep); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != "fresh copy" {
		t.Fatalf("a kept copy was replaced: %s", data)
	}
	if err := Copy(login, target, nil); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != "shared" {
		t.Fatalf("copy = %s", data)
	}
}
