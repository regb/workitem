package secrets_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/secrets"
	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.RunIsolatedTests(m.Run)) }

func TestSecretsAreKeptAsPrivateFiles(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store := secrets.New(root)
	store.Now = func() time.Time { return at }
	info, err := store.Set("claude-host1", []byte("token-one\n"))
	if err != nil || info.Name != "claude-host1" || !info.SetAt.Equal(at) {
		t.Fatalf("set: %+v %v", info, err)
	}
	dir, err := os.Stat(filepath.Join(root, "secrets"))
	if err != nil || dir.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v %v", dir.Mode(), err)
	}
	file, err := os.Stat(filepath.Join(root, "secrets", "claude-host1"))
	if err != nil || file.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", file.Mode(), err)
	}
	values, err := store.Resolve(map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "claude-host1"})
	if err != nil || values["CLAUDE_CODE_OAUTH_TOKEN"] != "token-one" {
		t.Fatalf("resolve: %v %v", values, err)
	}
	// Set again, it replaces the value, whole, and leaves nothing staged.
	later := at.Add(time.Hour)
	store.Now = func() time.Time { return later }
	if _, err := store.Set("claude-host1", []byte("token-two")); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(root, "secrets"))
	if len(entries) != 1 {
		t.Fatalf("entries: %v", entries)
	}
	list, err := store.List()
	if err != nil || len(list) != 1 || !list[0].SetAt.Equal(later) {
		t.Fatalf("list: %+v %v", list, err)
	}
	// A loosened directory is made private again.
	if err := os.Chmod(filepath.Join(root, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Set("other", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if dir, _ := os.Stat(filepath.Join(root, "secrets")); dir.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode %v", dir.Mode())
	}
	if err := store.Delete("claude-host1"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("claude-host1"); !errors.Is(err, apperr.NotFound) {
		t.Fatalf("delete again: %v", err)
	}
}

func TestSecretNamesAreNeverPaths(t *testing.T) {
	store := secrets.New(t.TempDir())
	for _, name := range []string{"", "../escape", "a/b", ".hidden", "..", "A", "has space", "dot.ted", strings.Repeat("a", 65), "-lead"} {
		if _, err := store.Set(name, []byte("x")); !errors.Is(err, apperr.Invalid) {
			t.Errorf("set %q: %v", name, err)
		}
		if err := store.Delete(name); !errors.Is(err, apperr.Invalid) {
			t.Errorf("delete %q: %v", name, err)
		}
		if _, err := store.Resolve(map[string]string{"X": name}); !errors.Is(err, apperr.Invalid) {
			t.Errorf("resolve %q: %v", name, err)
		}
	}
	for _, value := range []string{"", "\n", "a\x00b", strings.Repeat("a", secrets.MaxValueBytes+1)} {
		if _, err := store.Set("ok", []byte(value)); !errors.Is(err, apperr.Invalid) {
			t.Errorf("value of %d bytes: %v", len(value), err)
		}
	}
}

// A secret not set fails as a precondition naming the variable and the
// secret; one that is not a private file, or is malformed, fails without
// saying its content.
func TestMissingAndUnsafeSecrets(t *testing.T) {
	root := t.TempDir()
	store := secrets.New(root)
	err := store.Check(map[string]string{"TOKEN": "absent"})
	var missing *secrets.MissingError
	if !errors.As(err, &missing) || !errors.Is(err, apperr.Precondition) || missing.Variable != "TOKEN" || missing.Secret != "absent" || !strings.Contains(err.Error(), "wi secret set absent") {
		t.Fatalf("missing: %v", err)
	}
	if list, err := store.List(); err != nil || len(list) != 0 {
		t.Fatalf("list of none: %v %v", list, err)
	}
	if _, err := store.Set("real", []byte("value")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "secrets")
	// A link is refused, wherever it points.
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte(`{"value":"planted"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resolve(map[string]string{"X": "linked"}); err == nil {
		t.Fatal("followed a link")
	}
	// A file others may read is refused.
	if err := os.WriteFile(filepath.Join(dir, "open"), []byte(`{"value":"exposed"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resolve(map[string]string{"X": "open"}); err == nil || strings.Contains(err.Error(), "exposed") {
		t.Fatalf("read a shared file: %v", err)
	}
	// A malformed one is reported without its content, and listed with no
	// time so that it can be replaced.
	if err := os.WriteFile(filepath.Join(dir, "broken"), []byte("not json: hunter2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Resolve(map[string]string{"X": "broken"}); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("malformed: %v", err)
	}
	list, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, info := range list {
		names = append(names, info.Name)
		if info.Name == "broken" && !info.SetAt.IsZero() {
			t.Fatalf("malformed secret has a time: %+v", info)
		}
	}
	if strings.Join(names, ",") != "broken,linked,open,real" {
		t.Fatalf("listed %v", names)
	}
}

func TestOldSecrets(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	if (secrets.Info{SetAt: now.AddDate(0, -10, 0)}).Old(now) {
		t.Fatal("ten months is not old")
	}
	if !(secrets.Info{SetAt: now.AddDate(0, -11, -5)}).Old(now) {
		t.Fatal("eleven months is old")
	}
}
