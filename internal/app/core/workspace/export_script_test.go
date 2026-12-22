package workspace

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An export keeps its index in the slot, and reads only what changed since.
// Its snapshot is the working tree all the same, whatever changed and
// whatever became of that index.
func TestExportScriptKeepsItsIndex(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=T", "-c", "user.email=t@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	export := func(excluded ...string) {
		t.Helper()
		cmd := exec.Command("sh", append([]string{"-c", exportScript, "sh", "work", git("rev-parse", "HEAD"), "--"}, excluded...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=w", "GIT_AUTHOR_EMAIL=w@localhost", "GIT_COMMITTER_NAME=w", "GIT_COMMITTER_EMAIL=w@localhost")
		cmd.Stdin = strings.NewReader("ignored\n")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("export: %v %s", err, &stderr)
		}
	}
	files := func() string { return git("ls-tree", "-r", "--name-only", "refs/wi/export/snapshot") }
	content := func(name string) string { return git("show", "refs/wi/export/snapshot:"+name) }
	kept := filepath.Join(dir, ".git", "wi-export-index")

	git("init", "-q", "-b", "work")
	write("a", "one")
	write("b", "bee")
	write("c", "sea")
	git("add", "a", "b", "c")
	git("commit", "-q", "-m", "first")
	write("ignored", "x")
	export()
	if files() != "a\nb\nc" {
		t.Fatalf("first snapshot: %q", files())
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("the export kept no index: %v", err)
	}
	// The same size, at once, and with its former time: what only the
	// comparison with the index's own time tells apart.
	info, err := os.Stat(filepath.Join(dir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	write("a", "two")
	export()
	if content("a") != "two" {
		t.Fatalf("a same-size change: %q", content("a"))
	}
	write("a", "six")
	if err := os.Chtimes(filepath.Join(dir, "a"), info.ModTime(), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	export()
	if content("a") != "six" {
		t.Fatalf("a same-size change with another time: %q", content("a"))
	}
	// A deletion, a new file and an excluded one; then the opposite.
	if err := os.Remove(filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	write("new", "n")
	write("attached", "z")
	export(":(exclude,literal)attached")
	if files() != "a\nc\nnew" {
		t.Fatalf("snapshot: %q", files())
	}
	export()
	if files() != "a\nattached\nc\nnew" {
		t.Fatalf("no longer excluded: %q", files())
	}
	export(":(exclude,literal)attached")
	if files() != "a\nc\nnew" {
		t.Fatalf("excluded again: %q", files())
	}
	// Another head.
	git("add", "a", "new")
	git("commit", "-q", "-m", "second")
	export()
	if files() != "a\nattached\nc\nnew" || git("rev-parse", "refs/wi/export/snapshot^") != git("rev-parse", "HEAD") {
		t.Fatalf("after a commit: %q", files())
	}
	// An unusable index costs only time.
	if err := os.WriteFile(kept, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	write("c", "saw")
	export()
	if content("c") != "saw" {
		t.Fatalf("after a broken index: %q", content("c"))
	}
	if left, _ := filepath.Glob(kept + "-*"); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}
