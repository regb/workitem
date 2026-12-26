package direnv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/plugin"
)

// slotScript prints the slot's environment, an empty entry, then its
// environment with the checkout's .envrc. It prints nothing for a checkout
// without one, and ends with noDirenv where the slot has no direnv.
const slotScript = `[ -f .envrc ] || exit 0
command -v direnv >/dev/null 2>&1 || exit 90
direnv allow . && env -0 && printf '\0' && exec direnv exec . env -0`

const noDirenv = 90

// maxSlotEnvironment bounds what is read of a slot's environment.
const maxSlotEnvironment = 4 << 20

// slotEnvironment loads a checkout's .envrc inside a slot that encloses its
// processes, with the slot's own direnv: the file is the repository's code,
// which runs there and never on the host. It keeps what the .envrc changes.
func slotEnvironment(ctx context.Context, r plugin.EnvironmentRequest) (plugin.Patch, error) {
	patch := plugin.Patch{Set: map[string]string{}}
	environment := make([]string, 0, len(r.Values))
	names := make([]string, 0, len(r.Values))
	for key, value := range r.Values {
		environment, names = append(environment, key+"="+value), append(names, key)
	}
	slices.Sort(environment)
	slices.Sort(names)
	stdout, stderr := &bounded{limit: maxSlotEnvironment}, &bounded{limit: 64 << 10}
	code, err := r.Exec(ctx, contract.ExecRequest{Argv: []string{"/bin/sh", "-c", slotScript}, Environment: environment, Explicit: names, Stdout: stdout, Stderr: stderr, StopProcessGroup: true})
	switch {
	case ctx.Err() != nil:
		return patch, ctx.Err()
	case err != nil:
		return patch, fmt.Errorf("load worktree .envrc in the slot: %w", err)
	case code == noDirenv:
		return patch, errors.New("the worktree has an .envrc, and its slot has no direnv to load it")
	case code != 0:
		return patch, fmt.Errorf("load worktree .envrc in the slot: exit status %d: %s", code, lastLines(stderr.String(), 5))
	case stdout.truncated:
		return patch, errors.New("load worktree .envrc in the slot: its environment is too large")
	case stdout.Len() == 0:
		return patch, nil
	}
	before, after, ok := strings.Cut(stdout.String(), "\x00\x00")
	if !ok {
		return patch, errors.New("load worktree .envrc in the slot: unexpected output")
	}
	given := map[string]string{}
	for _, entry := range strings.Split(before, "\x00") {
		key, value, _ := strings.Cut(entry, "=")
		given[key] = value
	}
	for _, entry := range strings.Split(after, "\x00") {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" || strings.HasPrefix(key, "DIRENV_") || shellVariable(key) {
			continue
		}
		if old, had := given[key]; !had || old != value {
			patch.Set[key] = value
		}
	}
	return patch, nil
}

// bounded keeps the first limit bytes written to it.
type bounded struct {
	bytes.Buffer
	limit     int
	truncated bool
}

func (b *bounded) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); len(p) > room {
		b.truncated = true
		b.Buffer.Write(p[:room])
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(lines[max(len(lines)-n, 0):], "\n")
}
