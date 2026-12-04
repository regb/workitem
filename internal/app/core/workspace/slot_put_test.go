package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/repofiles"
)

func TestHostPut(t *testing.T) {
	dir := t.TempDir()
	claim := model.WorkspaceClaim{ID: "claim", Generation: 1, Path: dir}
	m := model.Manifest{ID: "item", Checkout: model.Checkout{Claim: &claim}}
	current := m
	s := &hostSlot{claim: claim, manifest: m, slots: NewSlots(&slotGit{}, func(context.Context, contract.ResolveOptions) (model.Manifest, error) { return current, nil })}
	if err := s.Put(t.Context(), "config/private", []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(t.Context(), "config/private", []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "config/private"))
	info, _ := os.Stat(filepath.Join(dir, "config/private"))
	if string(data) != "new" || info.Mode().Perm() != 0o644 {
		t.Fatal(string(data), info.Mode())
	}
	for _, path := range []string{"", ".", "..", "../outside", "/absolute", "a/../b", ".git/config", ".GIT/config", "config/.git/x", "a\\b", "a\x00b", "a\nb"} {
		if err := s.Put(t.Context(), path, nil, 0o600); err == nil {
			t.Fatalf("accepted path %q", path)
		}
	}
	for _, mode := range []fs.FileMode{0, 0o777, fs.ModeSymlink | 0o600, fs.ModeSetuid | 0o755} {
		if err := s.Put(t.Context(), "bad-mode", nil, mode); err == nil {
			t.Fatalf("accepted mode %v", mode)
		}
	}
	if err := s.Put(t.Context(), "large", make([]byte, repofiles.MaxBytes+1), 0o600); err == nil {
		t.Fatal("accepted oversized upload")
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "config/private"), filepath.Join(dir, "internal")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("config", filepath.Join(dir, "internal-dir")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"linked/secret", "internal", "internal-dir/private", "config"} {
		if err := s.Put(t.Context(), path, []byte("bad"), 0o600); err == nil {
			t.Fatalf("followed symlink %s", path)
		}
	}
	if err := os.Link(filepath.Join(dir, "config/private"), filepath.Join(dir, "hardlink")); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(t.Context(), "hardlink", []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "config/private")); string(data) != "new" {
		t.Fatal("modified hardlink target")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Put(ctx, "cancelled", nil, 0o600); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, replacement := range []*model.WorkspaceClaim{nil, {ID: "new", Generation: 1}, {ID: "claim", Generation: 2}} {
		current.Checkout.Claim = replacement
		if err := s.Put(t.Context(), "stale", nil, 0o600); !errors.Is(err, apperr.Stale) {
			t.Fatalf("stale put: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "stale")); !os.IsNotExist(err) {
		t.Fatal("stale upload wrote a file")
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "config", ".wi-put-*")); len(files) != 0 {
		t.Fatal(files)
	}
}
