package git

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A merge checks for the identity of its commit before it starts: without
// one, it names what to set.
func TestCommitIdentity(t *testing.T) {
	dir := t.TempDir()
	gitIn := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	gitIn("init", "-q")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	// Git refuses to guess an identity, as it does on a host without a
	// domain.
	gitIn("config", "user.useConfigOnly", "true")
	err := (Client{}).CommitIdentity(context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "git config --global user.name") {
		t.Fatalf("no identity: %v", err)
	}
	gitIn("config", "user.name", "Merger")
	gitIn("config", "user.email", "merger@example.invalid")
	if err := (Client{}).CommitIdentity(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
}
