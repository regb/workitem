package workspace

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/regb/workitem/internal/app/contract"
	gitpkg "github.com/regb/workitem/internal/git"
)

// GitOperations implements checkout Git commands through Exec. A slot need not
// implement a second set of Git methods or expose files on the daemon's host.
func GitOperations(slot Slot) CheckoutGit {
	path := "git"
	if configured, ok := slot.(interface{ gitExecutable() string }); ok {
		path = configured.gitExecutable()
	}
	client := gitpkg.New(path)
	client.RunCommand = func(ctx context.Context, cmd *exec.Cmd) error {
		// The helper's directory is always the slot root, given as ".". Exec
		// supplies that root, which may have no corresponding path on the
		// daemon's host. Any other directory would be silently replaced by it.
		argv := []string{cmd.Args[0]}
		for i := 1; i < len(cmd.Args); i++ {
			if cmd.Args[i] == "-C" {
				if i+1 >= len(cmd.Args) || cmd.Args[i+1] != "." {
					return fmt.Errorf("checkout Git command names a directory other than the slot root: %q", cmd.Args[i:min(i+2, len(cmd.Args))])
				}
				i++
				continue
			}
			argv = append(argv, cmd.Args[i])
		}
		if cmd.Dir != "" && cmd.Dir != "." {
			return fmt.Errorf("checkout Git command runs in %q, not the slot root", cmd.Dir)
		}
		stdout, stderr := cmd.Stdout, cmd.Stderr
		var bound *boundedOutput
		if _, onHost := slot.(*hostSlot); !onHost {
			// What a slot prints is the slot's to choose: bound it, and stop
			// the command once it passes the bound.
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			bound = &boundedOutput{limit: slotGitLimit(argv[1:]), stop: cancel}
			stdout, stderr = bound.wrap(cmd.Stdout), bound.wrap(cmd.Stderr)
		}
		code, err := slot.Exec(ctx, ExecRequest{Argv: argv, Environment: cmd.Env, Explicit: beyondInherited(cmd.Env), Stdin: cmd.Stdin, Stdout: stdout, Stderr: stderr})
		if bound != nil && bound.exceeded() {
			return fmt.Errorf("git %s in slot: output exceeds %d bytes", gitSubcommand(argv[1:]), bound.limit)
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if code != 0 {
			return fmt.Errorf("command exited with status %d", code)
		}
		return nil
	}
	client.PathExists = func(ctx context.Context, _, path string) (bool, error) {
		code, err := slot.Exec(ctx, ExecRequest{Argv: []string{"test", "-e", path}})
		if err != nil {
			return false, err
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if code == 0 {
			return true, nil
		}
		if code == 1 {
			return false, nil
		}
		return false, fmt.Errorf("inspect Git operation marker: test exited with status %d", code)
	}
	return CheckoutGit{client: client}
}

// MaxSlotGitOutput bounds what one checkout Git command run in a slot other
// than the host's may print, standard output and error together: a ref, a
// status line, a message. A slot printing without end is stopped there.
var MaxSlotGitOutput int64 = 4 << 20

// MaxSlotGitListing bounds the listings of a large checkout instead: its
// files, its status, the paths a change touches.
var MaxSlotGitListing int64 = 64 << 20

// slotGitListings are the Git commands whose output grows with the
// checkout.
var slotGitListings = map[string]bool{"ls-files": true, "status": true, "diff": true, "ls-tree": true}

// slotGitLimit is the output bound of a Git command, args after "git".
func slotGitLimit(args []string) int64 {
	if slotGitListings[gitSubcommand(args)] {
		return MaxSlotGitListing
	}
	return MaxSlotGitOutput
}

// gitSubcommand is the command of Git arguments, past the global options.
func gitSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-c" || arg == "-C" || arg == "--git-dir" || arg == "--work-tree" || arg == "--namespace":
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			return arg
		}
	}
	return ""
}

// boundedOutput counts what a command writes to its outputs and discards
// everything past the limit, cancelling the command when it passes it.
type boundedOutput struct {
	mu      sync.Mutex
	limit   int64
	written int64
	over    bool
	stop    func()
}

func (b *boundedOutput) wrap(w io.Writer) io.Writer {
	if w == nil {
		return nil
	}
	return boundedWriter{bound: b, w: w}
}

func (b *boundedOutput) exceeded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.over
}

type boundedWriter struct {
	bound *boundedOutput
	w     io.Writer
}

func (w boundedWriter) Write(p []byte) (int, error) {
	b := w.bound
	b.mu.Lock()
	if b.over || b.written+int64(len(p)) > b.limit {
		first := !b.over
		b.over = true
		b.mu.Unlock()
		if first {
			b.stop()
		}
		return len(p), nil
	}
	b.written += int64(len(p))
	// Writes are serialized: both outputs may share one buffer.
	defer b.mu.Unlock()
	return w.w.Write(p)
}

func (s *hostSlot) gitExecutable() string {
	if configured, ok := s.slots.git.(interface{ Executable() string }); ok {
		return configured.Executable()
	}
	return "git"
}

// beyondInherited names the variables of env that are not this process's
// own: what a Git helper set on purpose (an identity, a date, an index),
// which therefore crosses into an enclosing slot.
func beyondInherited(env []string) []string {
	own := map[string]bool{}
	for _, entry := range os.Environ() {
		own[entry] = true
	}
	names := []string{}
	for _, entry := range env {
		if !own[entry] {
			key, _, _ := strings.Cut(entry, "=")
			names = append(names, key)
		}
	}
	return names
}

// CheckoutGit is a helper, not a capability required of slot implementations.
// All paths passed to its client are relative to the slot root.
type CheckoutGit struct{ client gitpkg.Client }

func (g CheckoutGit) CommitAll(ctx context.Context, message string, excluded ...string) (string, error) {
	return g.client.CommitAllExcept(ctx, ".", message, excluded)
}

// AmendAll folds the checkout's changes into its last commit; an empty
// message keeps the commit's own.
func (g CheckoutGit) AmendAll(ctx context.Context, message string, excluded ...string) (string, error) {
	return g.client.AmendAllExcept(ctx, ".", message, excluded)
}

func (g CheckoutGit) ListFiles(ctx context.Context) ([]string, error) {
	return g.client.ListFiles(ctx, ".")
}

func (g CheckoutGit) CurrentBranch(ctx context.Context) (string, error) {
	return g.client.CurrentBranch(ctx, ".")
}
func (g CheckoutGit) Head(ctx context.Context) (string, error) { return g.client.Head(ctx, ".") }
func (g CheckoutGit) StatusPorcelain(ctx context.Context) (string, error) {
	return g.client.StatusPorcelain(ctx, ".")
}
func (g CheckoutGit) StatusPaths(ctx context.Context) ([]string, error) {
	return g.client.StatusPaths(ctx, ".")
}
func (g CheckoutGit) UpdateIndexRefresh(ctx context.Context) error {
	return g.client.UpdateIndexRefresh(ctx, ".")
}
func (g CheckoutGit) ReadTreeMergeUpdate(ctx context.Context, old, next string) error {
	return g.client.ReadTreeMergeUpdate(ctx, ".", old, next)
}
func (g CheckoutGit) EnsureClean(ctx context.Context) error { return g.client.EnsureClean(ctx, ".") }
func (g CheckoutGit) EnsureNoOperationInProgress(ctx context.Context, action string) error {
	return g.client.EnsureNoOperationInProgress(ctx, ".", action)
}
func (g CheckoutGit) EnsureNoUnmerged(ctx context.Context) error {
	return g.client.EnsureNoUnmerged(ctx, ".")
}
func (g CheckoutGit) Rebase(ctx context.Context, target string) error {
	return g.client.RebaseOnto(ctx, ".", target)
}
func (g CheckoutGit) IgnoredPaths(ctx context.Context) ([]string, error) {
	return g.client.IgnoredPaths(ctx, ".")
}
func (g CheckoutGit) UntrackedFiles(ctx context.Context) ([]string, error) {
	return g.client.UntrackedFiles(ctx, ".")
}
func (g CheckoutGit) ReviewResolve(ctx context.Context, ref string) (string, error) {
	return g.client.ReviewResolve(ctx, ".", ref)
}
func (g CheckoutGit) ReviewFiles(ctx context.Context, base, head string) ([]contract.ReviewPath, bool, error) {
	paths, truncated, err := g.client.ReviewFiles(ctx, ".", base, head, true)
	result := make([]contract.ReviewPath, len(paths))
	for i, p := range paths {
		result[i] = contract.ReviewPath{Path: p.Path, Change: p.Change}
	}
	return result, truncated, err
}
