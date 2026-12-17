package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/model"
)

// The keep list is read from the integration branch in the store: an
// item's own branch cannot widen it, and an invalid one is refused.
func TestRepositoryKeepPathsComeFromTheIntegrationBranch(t *testing.T) {
	work, store := t.TempDir(), filepath.Join(t.TempDir(), "store.git")
	run := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(content, branch string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(work, ".config"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, ".config", "wi.toml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		run(work, "add", ".config/wi.toml")
		run(work, "commit", "-q", "-m", branch)
		run(work, "push", "-q", "-f", store, "HEAD:refs/heads/"+branch)
	}
	run(work, "init", "-q", "-b", "main")
	run(work, "config", "user.name", "Test")
	run(work, "config", "user.email", "test@example.test")
	run(filepath.Dir(store), "init", "-q", "--bare", store)
	a := New(nil, nil)
	m := model.Manifest{Repository: model.Repository{IntegrationBranch: "main", CurrentRoot: store}}
	if keep, err := a.repositoryKeepPaths(t.Context(), m); err != nil || len(keep) != 0 {
		t.Fatalf("a store without the file keeps %q: %v", keep, err)
	}
	commit("[workspace]\nkeep = [\"node_modules\"]\n", "main")
	commit("[workspace]\nkeep = [\"node_modules\", \"secrets\"]\n", "wi/item")
	if keep, err := a.repositoryKeepPaths(t.Context(), m); err != nil || !slices.Equal(keep, []string{"node_modules"}) {
		t.Fatalf("keep = %q: %v", keep, err)
	}
	commit("[workspace]\nkeep = [\"../outside\"]\n", "main")
	if _, err := a.repositoryKeepPaths(t.Context(), m); err == nil || !strings.Contains(err.Error(), "workspace.keep") {
		t.Fatalf("a keep path escaping the checkout was accepted: %v", err)
	}
}
