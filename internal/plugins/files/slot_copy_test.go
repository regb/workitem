package files_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/repofiles"
	"github.com/regb/workitem/internal/testutil"
)

func TestSkippedAndRemovedCopiesKeepEdits(t *testing.T) {
	store, worktree := checkout(t)
	source := t.TempDir()
	for _, p := range []string{"edited", "missing", "removed", "skip"} {
		if _, err := repofiles.Put(source, p, []byte("original")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := run(t, store, worktree, source, nil, "first"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "edited"), []byte("user edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(worktree, "missing")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"edited", "missing", "removed"} {
		if err := repofiles.Remove(source, p); err != nil {
			t.Fatal(err)
		}
	}
	warnings, err := run(t, store, worktree, source, map[string]any{"skip": []string{"skip"}}, "second")
	if err != nil || len(warnings) != 1 || !strings.Contains(warnings[0], "edited") {
		t.Fatal(warnings, err)
	}
	if content, _ := os.ReadFile(filepath.Join(worktree, "edited")); string(content) != "user edit" {
		t.Fatal(string(content))
	}
	for _, p := range []string{"missing", "removed", "skip"} {
		if _, err := os.Stat(filepath.Join(worktree, p)); !os.IsNotExist(err) {
			t.Fatal(p, err)
		}
	}
}

func TestCopiedFilesRecordRejectsMalformedAndEscapingPaths(t *testing.T) {
	store, worktree := checkout(t)
	source := t.TempDir()
	gitdir := strings.TrimSpace(testutil.Git(t, "-C", worktree, "rev-parse", "--absolute-git-dir"))
	for _, data := range []string{`{broken`, `{"files":{"../outside":"digest"}}`} {
		if err := os.WriteFile(filepath.Join(gitdir, "wi-files.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := run(t, store, worktree, source, nil, "claim"); err == nil {
			t.Fatal("accepted malformed record", data)
		}
	}
}
