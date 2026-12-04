package files

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/repofiles"
)

type copies struct {
	ClaimID string            `json:"claim_id"`
	Files   map[string]string `json:"files"`
}

// Keep the record in the checkout's Git directory, matching the host-side
// repository-file API. Only Exec accesses it; checkout paths need not be on
// the daemon's filesystem.
const readRecord = `p=$(git rev-parse --git-path wi-files.json) || exit
if test -f "$p"; then cat -- "$p"; fi`

const writeRecord = `p=$(git rev-parse --git-path wi-files.json) || exit
umask 077
t=$(mktemp "$p.XXXXXX") || exit
trap 'rm -f -- "$t"' EXIT HUP INT TERM
cat > "$t" && mv -f -- "$t" "$p"`

// Refuse symlinks before reading or deleting stale copies. Arguments are
// separate from the script and every stored path is validated in Go as well.
const safePath = `p=$1
part=$p
while :; do
  test ! -L "$part" || exit 2
  case "$part" in */*) part=${part%/*} ;; *) break ;; esac
done
`

func copyFiles(ctx context.Context, request plugin.SetupRequest, skip map[string]bool) ([]string, error) {
	stored, err := repofiles.List(request.FilesDir)
	if err != nil {
		return nil, err
	}
	record, err := output(ctx, request, []string{"/bin/sh", "-c", readRecord}, 1<<20)
	if err != nil {
		return nil, err
	}
	previous := copies{Files: map[string]string{}}
	if len(record) != 0 {
		if err := json.Unmarshal(record, &previous); err != nil {
			return nil, fmt.Errorf("read copied-files record: %w", err)
		}
	}
	paths := map[string]bool{}
	for _, file := range stored {
		paths[file.Path] = true
	}
	for p := range previous.Files {
		if err := repofiles.ValidPath(p); err != nil {
			return nil, fmt.Errorf("invalid copied-files record: %w", err)
		}
		paths[p] = true
	}
	args := []string{"git", "--literal-pathspecs", "ls-files", "-z", "--"}
	for p := range paths {
		args = append(args, p)
	}
	tracked := map[string]bool{}
	if len(paths) != 0 {
		listed, err := output(ctx, request, args, 1<<20)
		if err != nil {
			return nil, err
		}
		for _, p := range strings.Split(string(listed), "\x00") {
			tracked[p] = true
		}
	}
	warnings := []string{}
	placed := copies{ClaimID: request.Subject.ClaimID, Files: map[string]string{}}
	for _, file := range stored {
		if skip[file.Path] {
			continue
		}
		if tracked[file.Path] {
			warnings = append(warnings, fmt.Sprintf("wi file %s is shadowed by the repository's tracked %s; not copied", file.Path, file.Path))
			continue
		}
		content, err := repofiles.Read(request.FilesDir, file.Path)
		if err != nil {
			return warnings, err
		}
		if err := request.Put(ctx, file.Path, content, 0o600); err != nil {
			return warnings, fmt.Errorf("copy %s: %w", file.Path, err)
		}
		placed.Files[file.Path] = repofiles.Digest(content)
		fmt.Fprintf(request.Log, "copied %s\n", file.Path)
	}
	for p, digest := range previous.Files {
		if _, kept := placed.Files[p]; kept || tracked[p] {
			continue
		}
		content, err := output(ctx, request, []string{"/bin/sh", "-c", safePath + `if test -e "$p"; then test -f "$p" && cat -- "$p"; else exit 3; fi`, "wi-files", p}, repofiles.MaxBytes)
		if err != nil && ctx.Err() != nil {
			return warnings, ctx.Err()
		}
		if exit, ok := err.(exitError); ok && exit == 3 {
			continue
		}
		if err != nil || repofiles.Digest(content) != digest {
			warnings = append(warnings, fmt.Sprintf("left %s in %s: it is no longer a copied wi file but was edited", p, request.Slot))
			continue
		}
		if _, err := output(ctx, request, []string{"/bin/sh", "-c", safePath + `rm -f -- "$p"`, "wi-files", p}, 0); err != nil {
			return warnings, err
		}
		fmt.Fprintf(request.Log, "removed %s\n", p)
	}
	encoded, err := json.Marshal(placed)
	if err != nil {
		return warnings, err
	}
	_, err = execute(ctx, request, []string{"/bin/sh", "-c", writeRecord}, bytes.NewReader(encoded), io.Discard)
	return warnings, err
}

type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func execute(ctx context.Context, request plugin.SetupRequest, argv []string, input io.Reader, out io.Writer) (int, error) {
	env := []string{}
	for key, value := range request.Environment {
		if !strings.HasPrefix(key, "GIT_") {
			env = append(env, key+"="+value)
		}
	}
	sort.Strings(env)
	code, err := request.Exec(ctx, contract.ExecRequest{Argv: argv, Environment: env, Stdin: input, Stdout: out, Stderr: request.Log, StopProcessGroup: true})
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && code != 0 {
		err = exitError(code)
	}
	return code, err
}

type boundedOutput struct {
	bytes.Buffer
	limit int
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, fmt.Errorf("slot output exceeds %d bytes", b.limit)
	}
	return b.Buffer.Write(p)
}
func output(ctx context.Context, request plugin.SetupRequest, argv []string, limit int) ([]byte, error) {
	out := &boundedOutput{limit: limit}
	_, err := execute(ctx, request, argv, nil, out)
	return out.Bytes(), err
}
