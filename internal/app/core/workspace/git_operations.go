package workspace

import (
	"context"
	"fmt"
	"os/exec"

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
		code, err := slot.Exec(ctx, ExecRequest{Argv: argv, Environment: cmd.Env, Stdin: cmd.Stdin, Stdout: cmd.Stdout, Stderr: cmd.Stderr})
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

func (s *hostSlot) gitExecutable() string {
	if configured, ok := s.slots.git.(interface{ Executable() string }); ok {
		return configured.Executable()
	}
	return "git"
}

// CheckoutGit is a helper, not a capability required of slot implementations.
// All paths passed to its client are relative to the slot root.
type CheckoutGit struct{ client gitpkg.Client }

func (g CheckoutGit) CommitAll(ctx context.Context, message string, excluded ...string) (string, error) {
	return g.client.CommitAllExcept(ctx, ".", message, excluded)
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
