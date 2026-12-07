package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// gitIdentity gives the slot's home the Git identity of the daemon's
// user: user.name and user.email from the host's global configuration, as
// commits in a host worktree carry. Without it, Git in the slot, whose home
// is its own, guesses one from the user and host names, and refuses to
// commit when the host has no domain. The checkout's own configuration
// still overrides it. An existing file, a retried create's, is kept.
func (d Driver) gitIdentity(ctx context.Context, home string) error {
	target := filepath.Join(home, ".gitconfig")
	if _, err := os.Lstat(target); err == nil {
		return nil
	}
	git, err := lookPathIn("git", d.searchPath())
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, key := range []string{"user.name", "user.email"} {
		out, err := exec.CommandContext(ctx, git, "config", "--global", "--get", key).Output()
		value := strings.TrimSpace(string(out))
		if err != nil || value == "" || strings.ContainsAny(value, "\n\x00") {
			continue
		}
		// Git writes the file, quoting the value as its syntax needs.
		if out, err := exec.CommandContext(ctx, git, "config", "--file", target, key, value).CombinedOutput(); err != nil {
			return &os.PathError{Op: "set " + key, Path: target, Err: errorString(strings.TrimSpace(string(out)))}
		}
	}
	return nil
}

type errorString string

func (e errorString) Error() string { return string(e) }

// lookPathIn finds name on searchPath.
func lookPathIn(name, searchPath string) (string, error) {
	for _, dir := range filepath.SplitList(searchPath) {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}
