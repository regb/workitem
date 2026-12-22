// Package posixslot holds what the slot drivers that reach a POSIX system
// through a command-line client share: the container drivers (docker exec,
// container exec) and the ssh driver.
package posixslot

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// SystemPath is the PATH of wi's own commands in a slot: system
// directories only, never one the slot's user can write, such as a
// ~/.local/bin put first.
const SystemPath = "/usr/sbin:/usr/bin:/sbin:/bin"

// ParsePlatform reads the platform from the output of uname -s -m.
func ParsePlatform(out string) (slotprotocol.Platform, error) {
	fields := strings.Fields(out)
	if len(fields) != 2 {
		return slotprotocol.Platform{}, fmt.Errorf("unexpected uname output %q", strings.TrimSpace(out))
	}
	platform := slotprotocol.Platform{OS: strings.ToLower(fields[0])}
	switch fields[1] {
	case "x86_64", "amd64":
		platform.Arch = "amd64"
	case "aarch64", "arm64":
		platform.Arch = "arm64"
	default:
		platform.Arch = fields[1]
	}
	if err := platform.Validate(); err != nil {
		return slotprotocol.Platform{}, err
	}
	return platform, nil
}

// GitIdentityScript sets the Git identity $1 (name) and $2 (email) for the
// slot's user where it has none. A slot without Git is left alone.
const GitIdentityScript = `command -v git >/dev/null 2>&1 || exit 0
if [ -n "$1" ] && ! git config --global --get user.name >/dev/null; then git config --global user.name "$1" || exit 1; fi
if [ -n "$2" ] && ! git config --global --get user.email >/dev/null; then git config --global user.email "$2" || exit 1; fi`

// HostGitIdentity is the daemon's user's Git identity: user.name and
// user.email of the host's global configuration, each "" when unset.
func HostGitIdentity(ctx context.Context) (name, email string) {
	return hostGitConfig(ctx, "user.name"), hostGitConfig(ctx, "user.email")
}

// hostGitConfig reads key from the host's global Git configuration, or ""
// when it is unset, unreadable or not a single line.
func hostGitConfig(ctx context.Context, key string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "config", "--global", "--get", key).Output()
	value := strings.TrimSpace(string(out))
	if err != nil || strings.ContainsAny(value, "\n\x00") {
		return ""
	}
	return value
}

// StopScript ends the process recorded in the file $1 (its group when it
// leads one), escalating to SIGKILL after a grace period.
const StopScript = `p=$(cat "$1" 2>/dev/null) || exit 0
case $p in ''|*[!0-9]*) exit 0 ;; esac
[ "$p" -gt 1 ] || exit 0
kill -TERM "-$p" 2>/dev/null || kill -TERM "$p" 2>/dev/null || exit 0
i=0; while kill -0 "$p" 2>/dev/null && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done
kill -KILL "-$p" 2>/dev/null || kill -KILL "$p" 2>/dev/null
rm -f "$1"`

// Start starts cmd, a client whose process runs in a slot, with stdin as
// its input. Unlike a Cmd's own Stdin, a reader that is not a file is not
// waited for: Wait returns once the client exited, though the reader has
// more to give or never ends. A client whose connection broke is then seen
// to have exited.
func Start(cmd *exec.Cmd, stdin io.Reader) error {
	if stdin == nil {
		return cmd.Start()
	}
	if file, ok := stdin.(*os.File); ok {
		cmd.Stdin = file
		return cmd.Start()
	}
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(pipe, stdin)
		_ = pipe.Close()
	}()
	return nil
}

// WithoutPrefix returns env without its entries starting with prefix.
func WithoutPrefix(env []string, prefix string) []string {
	result := make([]string, 0, len(env))
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			result = append(result, entry)
		}
	}
	return result
}

// Client resolves a command-line client on searchPath, the daemon's PATH.
// An empty searchPath, or a client given as a path, leaves it to exec.
func Client(driver, client, searchPath string) (string, error) {
	if strings.ContainsRune(client, os.PathSeparator) || searchPath == "" {
		return client, nil
	}
	for _, dir := range strings.Split(searchPath, string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		candidate := dir + string(os.PathSeparator) + client
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s slot driver: %s not found on the daemon's PATH", driver, client)
}
