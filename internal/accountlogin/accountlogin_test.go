package accountlogin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/apperr"
)

func support(t *testing.T, provider string) agentdriver.AccountSupport {
	t.Helper()
	// The driver whose sign-in wi keeps as a login file.
	var s agentdriver.AccountSupport
	ok := false
	for _, each := range agentdriver.ProviderDrivers(provider) {
		if each.LoginFile != "" {
			s, ok = each, true
		}
	}
	if !ok {
		t.Fatalf("no provider %s", provider)
	}
	return s
}

const secret = "rt-accountlogin-test-value"

func TestCheck(t *testing.T) {
	chatgpt, agy := support(t, "chatgpt"), support(t, "antigravity")
	good := []byte(`{"openai-codex":{"type":"oauth","refresh":"` + secret + `","access":"a","expires":1},"openai":{"type":"api_key","key":"k"}}`)
	if err := Check(chatgpt, good); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"empty":        ``,
		"not json":     `{"openai-codex":`,
		"array":        `[]`,
		"no sign-in":   `{"openai":{"type":"api_key","key":"k"}}`,
		"api key only": `{"openai-codex":{"type":"api_key","key":"k"}}`,
		"bad entry":    `{"openai-codex":{"type":"oauth","refresh":"r"},"x":3}`,
		"too large":    `{"openai-codex":{"type":"oauth","refresh":"` + strings.Repeat("r", MaxSize) + `"}}`,
	} {
		err := Check(chatgpt, []byte(content))
		if !errors.Is(err, apperr.Invalid) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error repeats the content", name)
		}
	}
	if err := Check(agy, []byte(`{"token":{"access_token":"a","refresh_token":"`+secret+`"},"auth_method":"consumer"}`)); err != nil {
		t.Fatal(err)
	}
	if err := Check(agy, []byte(`{"token":{"access_token":"a"}}`)); !errors.Is(err, apperr.Invalid) {
		t.Fatalf("agy without a refresh token: %v", err)
	}
}

// Write replaces the file atomically under the driver's lock directory,
// private to its owner, and waits for a lock an agent holds.
func TestWrite(t *testing.T) {
	chatgpt := support(t, "chatgpt")
	dir := filepath.Join(t.TempDir(), "logins", "box", "chatgpt", "work")
	first := []byte(`{"openai-codex":{"type":"oauth","refresh":"r1","access":"a","expires":1}}`)
	if err := Write(dir, chatgpt, first); err != nil {
		t.Fatal(err)
	}
	if !Present(dir, chatgpt) {
		t.Fatal("the login is not present")
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v %v", info, err)
	}
	path := filepath.Join(dir, "auth.json")
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", info, err)
	}
	// An agent holds the lock for a moment.
	if err := os.Mkdir(path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = os.Remove(path + ".lock")
		close(released)
	}()
	second := []byte(`{"openai-codex":{"type":"oauth","refresh":"r2","access":"a","expires":1}}`)
	if err := Write(dir, chatgpt, second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-released:
	default:
		t.Fatal("Write did not wait for the agent's lock")
	}
	if data, _ := os.ReadFile(path); string(data) != string(second) {
		t.Fatalf("file = %s", data)
	}
	if _, err := os.Stat(path + ".lock"); !os.IsNotExist(err) {
		t.Fatal("the lock was left behind")
	}
	// A lock older than proper-lockfile's staleness is a dead process's.
	if err := os.Mkdir(path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(path+".lock", old, old); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, chatgpt, first); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("directory holds %v", entries)
	}
	if err := Write(dir, chatgpt, []byte(`{}`)); !errors.Is(err, apperr.Invalid) {
		t.Fatalf("invalid content: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != string(first) {
		t.Fatal("invalid content replaced the login")
	}
}
