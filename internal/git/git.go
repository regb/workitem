package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/workspacefiles"
)

var ErrNotRepository = errors.New("not inside a git repository")

type WorktreeAddOptions = model.WorktreeAddOptions

type WorktreeInfo struct {
	Path     string
	Head     string
	Branch   string
	Bare     bool
	Detached bool
	Prunable string
}

type Client struct {
	Path string
	// RunCommand and PathExists let checkout helpers execute in a slot rather
	// than assuming that its paths name files on the daemon's host.
	RunCommand func(context.Context, *exec.Cmd) error
	PathExists func(context.Context, string, string) (bool, error)
}

func (c Client) run(ctx context.Context, cmd *exec.Cmd) error {
	if c.RunCommand != nil {
		return c.RunCommand(ctx, cmd)
	}
	return cmd.Run()
}

func (c Client) pathExists(ctx context.Context, dir, path string) (bool, error) {
	if c.PathExists != nil {
		return c.PathExists(ctx, dir, path)
	}
	_, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// Executable is the configured Git binary, also used by slot command helpers.
func (c Client) Executable() string {
	if c.Path == "" {
		return "git"
	}
	return c.Path
}

func New(path string) Client {
	if path == "" {
		path = "git"
	}
	return Client{Path: path}
}

func (c Client) DetectRepository(ctx context.Context, dir, revision string) (model.RepositoryInfo, error) {
	if dir == "" {
		dir = "."
	}
	root, err := c.output(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		bare, bareErr := c.output(ctx, dir, "rev-parse", "--is-bare-repository")
		if bareErr != nil || strings.TrimSpace(bare) != "true" {
			return model.RepositoryInfo{}, fmt.Errorf("%w: %v", ErrNotRepository, err)
		}
		root, err = c.output(ctx, dir, "rev-parse", "--absolute-git-dir")
		if err != nil {
			return model.RepositoryInfo{}, err
		}
	}
	root, err = filepath.Abs(strings.TrimSpace(root))
	if err != nil {
		return model.RepositoryInfo{}, fmt.Errorf("resolve repository root: %w", err)
	}

	common, err := c.output(ctx, root, "rev-parse", "--git-common-dir")
	if err != nil {
		return model.RepositoryInfo{}, fmt.Errorf("resolve git common directory: %w", err)
	}
	common = strings.TrimSpace(common)
	if !filepath.IsAbs(common) {
		common = filepath.Join(root, common)
	}
	common, err = filepath.Abs(common)
	if err != nil {
		return model.RepositoryInfo{}, fmt.Errorf("resolve git common directory: %w", err)
	}

	rev := "HEAD"
	if strings.TrimSpace(revision) != "" {
		rev = strings.TrimSpace(revision)
	}
	commit, err := c.output(ctx, root, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return model.RepositoryInfo{}, fmt.Errorf("resolve commit %q: %w", rev, err)
	}
	commit = strings.TrimSpace(commit)

	remote, err := c.output(ctx, root, "config", "--get", "remote.origin.url")
	if err != nil {
		remote = ""
	} else {
		remote = strings.TrimSpace(remote)
		remote, err = model.SanitizeRemoteURL(remote)
		if err != nil {
			return model.RepositoryInfo{}, fmt.Errorf("sanitize origin remote URL: %w", err)
		}
	}

	return model.RepositoryInfo{
		Repository: model.Repository{
			RootAtCreation:    root,
			GitCommonDir:      common,
			RemoteURL:         remote,
			CreatedFromCommit: commit,
		},
		Commit: commit,
	}, nil
}

// WorktreeSnapshot returns HEAD, branch, and porcelain-v2 status from one Git
// process. The status excludes branch metadata and is empty for a clean tree.
// It takes no optional locks, so observing never makes an agent's own Git
// command fail on index.lock.
func (c Client) WorktreeSnapshot(ctx context.Context, dir string) (head, branch, status string, err error) {
	output, err := c.output(ctx, dir, "--no-optional-locks", "status", "--porcelain=v2", "--branch", "--untracked-files=normal")
	if err != nil {
		return "", "", "", err
	}
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	statusLines := []string{}
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "# branch.oid "):
			head = strings.TrimSpace(strings.TrimPrefix(line, "# branch.oid "))
			if head == "(initial)" {
				head = ""
			}
		case strings.HasPrefix(line, "# branch.head "):
			branch = strings.TrimSpace(strings.TrimPrefix(line, "# branch.head "))
			if branch == "(detached)" {
				branch = ""
			}
		case strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "":
		default:
			statusLines = append(statusLines, line)
		}
	}
	return head, branch, strings.Join(statusLines, "\n"), nil
}

func (c Client) Head(ctx context.Context, dir string) (string, error) {
	out, err := c.output(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (c Client) StatusPorcelain(ctx context.Context, dir string) (string, error) {
	out, err := c.output(ctx, dir, "status", "--porcelain")
	if err != nil {
		return "", err
	}
	return out, nil
}

// UntrackedFiles lists every untracked file Git does not ignore, each
// file inside a new directory on its own, relative to the checkout root.
func (c Client) UntrackedFiles(ctx context.Context, dir string) ([]string, error) {
	out, err := c.output(ctx, dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	files := []string{}
	for _, file := range strings.Split(out, "\x00") {
		if file != "" {
			files = append(files, file)
		}
	}
	return files, nil
}

func (c Client) CurrentBranch(ctx context.Context, dir string) (string, error) {
	out, err := c.output(ctx, dir, "branch", "--show-current")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (c Client) BranchExists(ctx context.Context, repoRoot, branch string) (bool, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return false, fmt.Errorf("branch name is empty")
	}
	path := c.Path
	if path == "" {
		path = "git"
	}
	cmd := exec.CommandContext(ctx, path, "-C", repoRoot, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Env = repositoryEnvironment()
	b, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	text := strings.TrimSpace(string(b))
	if text != "" {
		return false, fmt.Errorf("git show-ref --verify refs/heads/%s: %s: %w", branch, text, err)
	}
	return false, fmt.Errorf("git show-ref --verify refs/heads/%s: %w", branch, err)
}

func (c Client) WorktreeAdd(ctx context.Context, opts WorktreeAddOptions) error {
	if strings.TrimSpace(opts.RepoRoot) == "" {
		return fmt.Errorf("repository root is required")
	}
	if strings.TrimSpace(opts.Path) == "" {
		return fmt.Errorf("worktree path is required")
	}
	args := []string{"worktree", "add"}
	if opts.NewBranch {
		if strings.TrimSpace(opts.Branch) == "" {
			return fmt.Errorf("branch is required when creating a new worktree branch")
		}
		args = append(args, "-b", opts.Branch)
		args = append(args, opts.Path)
		if strings.TrimSpace(opts.StartPoint) != "" {
			args = append(args, opts.StartPoint)
		}
		_, err := c.output(ctx, opts.RepoRoot, args...)
		return err
	}

	args = append(args, opts.Path)
	if strings.TrimSpace(opts.Branch) != "" {
		args = append(args, opts.Branch)
	} else if strings.TrimSpace(opts.StartPoint) != "" {
		args = append(args, opts.StartPoint)
	}
	_, err := c.output(ctx, opts.RepoRoot, args...)
	return err
}

func (c Client) Switch(ctx context.Context, dir, branch, startPoint string, create bool) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return fmt.Errorf("branch name is empty")
	}
	args := []string{"switch"}
	if create {
		args = append(args, "-c", branch)
		if strings.TrimSpace(startPoint) != "" {
			args = append(args, strings.TrimSpace(startPoint))
		}
	} else {
		args = append(args, branch)
	}
	_, err := c.output(ctx, dir, args...)
	return err
}

func (c Client) WorktreeRemove(ctx context.Context, repoRoot, path string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, path)
	_, err := c.output(ctx, repoRoot, args...)
	return err
}

func (c Client) DeleteBranch(ctx context.Context, repoRoot, branch string, force bool) error {
	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err := c.output(ctx, repoRoot, "branch", flag, branch)
	return err
}

func (c Client) DefaultBranch(ctx context.Context, repoRoot string) (string, error) {
	if out, err := c.output(ctx, repoRoot, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		branch := strings.TrimSpace(out)
		if _, name, ok := strings.Cut(branch, "/"); ok {
			branch = name
		}
		if exists, err := c.BranchExists(ctx, repoRoot, branch); err != nil {
			return "", err
		} else if exists {
			return branch, nil
		}
	}
	for _, branch := range []string{"main", "master", "develop", "trunk"} {
		exists, err := c.BranchExists(ctx, repoRoot, branch)
		if err != nil {
			return "", err
		}
		if exists {
			return branch, nil
		}
	}
	return "", fmt.Errorf("could not determine repository default branch; pass a target branch explicitly")
}

func (c Client) ResolveBranchSHA(ctx context.Context, repoRoot, branch string) (string, error) {
	return c.RevParse(ctx, repoRoot, "refs/heads/"+strings.TrimSpace(branch)+"^{commit}")
}

func (c Client) RevParse(ctx context.Context, dir, rev string) (string, error) {
	out, err := c.output(ctx, dir, "rev-parse", "--verify", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (c Client) EnsureClean(ctx context.Context, dir string) error {
	out, err := c.output(ctx, dir, "status", "--porcelain=v1", "-uall")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return fmt.Errorf("checkout has staged, unstaged, untracked, or unmerged changes")
	}
	return nil
}

// operationMarkers name the files Git keeps, in each worktree's own Git
// directory, while a multi-step operation is under way.
var operationMarkers = []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG"}

// gitPaths asks Git for the path of each name, as --git-path gives it, in one
// process. It returns nil when that call fails or prints anything but one
// line per name, so the caller can ask one name at a time, with gitPath, and
// keep that path's exact errors.
func (c Client) gitPaths(ctx context.Context, dir string, names []string) []string {
	args := []string{"rev-parse"}
	for _, name := range names {
		args = append(args, "--git-path", name)
	}
	out, err := c.output(ctx, dir, args...)
	if err != nil {
		return nil
	}
	paths := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(paths) != len(names) {
		return nil
	}
	for i := range paths {
		if paths[i] = strings.TrimSpace(paths[i]); paths[i] == "" {
			return nil
		}
	}
	return paths
}

// gitPath is the path of names[i]: from paths when gitPaths returned them,
// otherwise from its own call.
func (c Client) gitPath(ctx context.Context, dir string, names, paths []string, i int) (string, error) {
	if paths != nil {
		return paths[i], nil
	}
	out, err := c.output(ctx, dir, "rev-parse", "--git-path", names[i])
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (c Client) EnsureNoOperationInProgress(ctx context.Context, dir, action string) error {
	paths := c.gitPaths(ctx, dir, operationMarkers)
	for i, marker := range operationMarkers {
		path, err := c.gitPath(ctx, dir, operationMarkers, paths, i)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		if exists, err := c.pathExists(ctx, dir, path); err == nil && exists {
			return fmt.Errorf("cannot %s while Git operation marker %s exists", action, marker)
		} else if err != nil {
			return fmt.Errorf("inspect Git operation marker %s: %w", marker, err)
		}
	}
	return nil
}

// CommitAll commits every change in the worktree, untracked files included,
// to its current branch and returns the new commit. It skips hooks and signing:
// the commit preserves work as it is, without anyone there to answer a prompt.
func (c Client) CommitAll(ctx context.Context, dir, message string) (string, error) {
	return c.CommitAllExcept(ctx, dir, message, nil)
}

func (c Client) CommitAllExcept(ctx context.Context, dir, message string, excluded []string) (string, error) {
	if err := c.EnsureNoOperationInProgress(ctx, dir, "commit uncommitted changes"); err != nil {
		return "", err
	}
	args := []string{"add", "--all", "--", "."}
	for _, p := range excluded {
		if err := workspacefiles.ValidPath(p); err != nil {
			return "", err
		}
		args = append(args, ":(exclude,literal)"+p)
	}
	if _, err := c.output(ctx, dir, args...); err != nil {
		return "", err
	}
	if _, err := c.output(ctx, dir, "-c", "commit.gpgsign=false", "commit", "--no-verify", "--quiet", "-m", message); err != nil {
		return "", err
	}
	return c.Head(ctx, dir)
}

// AmendAllExcept folds every change, except the excluded paths, into the
// last commit. An empty message keeps the commit's own.
func (c Client) AmendAllExcept(ctx context.Context, dir, message string, excluded []string) (string, error) {
	if err := c.EnsureNoOperationInProgress(ctx, dir, "amend the last commit"); err != nil {
		return "", err
	}
	args := []string{"add", "--all", "--", "."}
	for _, p := range excluded {
		if err := workspacefiles.ValidPath(p); err != nil {
			return "", err
		}
		args = append(args, ":(exclude,literal)"+p)
	}
	if _, err := c.output(ctx, dir, args...); err != nil {
		return "", err
	}
	commit := []string{"-c", "commit.gpgsign=false", "commit", "--amend", "--allow-empty", "--no-verify", "--quiet"}
	if message == "" {
		commit = append(commit, "--no-edit")
	} else {
		commit = append(commit, "-m", message)
	}
	if _, err := c.output(ctx, dir, commit...); err != nil {
		return "", err
	}
	return c.Head(ctx, dir)
}

func (c Client) Rebase(ctx context.Context, dir, target string) error {
	_, err := c.output(ctx, dir, "rebase", "refs/heads/"+strings.TrimSpace(target))
	return err
}

func (c Client) RebaseAbort(ctx context.Context, dir string) error {
	_, err := c.output(ctx, dir, "rebase", "--abort")
	return err
}

func (c Client) ResetHard(ctx context.Context, dir, rev string) error {
	_, err := c.output(ctx, dir, "reset", "--hard", rev)
	return err
}

func (c Client) IsAncestor(ctx context.Context, repoRoot, ancestor, descendant string) (bool, error) {
	path := c.Path
	if path == "" {
		path = "git"
	}
	cmd := exec.CommandContext(ctx, path, "-C", repoRoot, "merge-base", "--is-ancestor", ancestor, descendant)
	cmd.Env = repositoryEnvironment()
	b, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	if text := strings.TrimSpace(string(b)); text != "" {
		return false, fmt.Errorf("git merge-base --is-ancestor: %s: %w", text, err)
	}
	return false, fmt.Errorf("git merge-base --is-ancestor: %w", err)
}

func (c Client) UpdateRef(ctx context.Context, repoRoot, ref, newSHA, oldSHA, message string) error {
	_, err := c.output(ctx, repoRoot, "update-ref", "-m", message, ref, newSHA, oldSHA)
	return err
}

func (c Client) ListWorktrees(ctx context.Context, repoRoot string) ([]WorktreeInfo, error) {
	out, err := c.output(ctx, repoRoot, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return ParseWorktreeList(out), nil
}

func ParseWorktreeList(out string) []WorktreeInfo {
	blocks := strings.Split(strings.TrimSpace(out), "\n\n")
	worktrees := make([]WorktreeInfo, 0, len(blocks))
	for _, block := range blocks {
		if strings.TrimSpace(block) == "" {
			continue
		}
		var wt WorktreeInfo
		for _, line := range strings.Split(block, "\n") {
			key, value, _ := strings.Cut(line, " ")
			switch key {
			case "worktree":
				wt.Path = value
			case "HEAD":
				wt.Head = value
			case "branch":
				wt.Branch = strings.TrimPrefix(value, "refs/heads/")
			case "bare":
				wt.Bare = true
			case "detached":
				wt.Detached = true
			case "prunable":
				wt.Prunable = value
			}
		}
		if wt.Path != "" {
			worktrees = append(worktrees, wt)
		}
	}
	return worktrees
}

func (c Client) TargetWorktreeForBranch(ctx context.Context, repoRoot, branch string) (*WorktreeInfo, error) {
	worktrees, err := c.ListWorktrees(ctx, repoRoot)
	if err != nil {
		return nil, err
	}
	for _, wt := range worktrees {
		if wt.Branch == branch {
			copy := wt
			return &copy, nil
		}
	}
	return nil, nil
}

func (c Client) DiffNameOnly(ctx context.Context, repoRoot, oldSHA, newSHA string) ([]string, error) {
	out, err := c.output(ctx, repoRoot, "diff", "--name-only", "-z", oldSHA, newSHA)
	if err != nil {
		return nil, err
	}
	return splitNUL(out), nil
}

func (c Client) StatusPaths(ctx context.Context, dir string) ([]string, error) {
	out, err := c.output(ctx, dir, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(out, "\x00")
	paths := []string{}
	for i := 0; i < len(fields); i++ {
		entry := fields[i]
		if entry == "" || len(entry) < 3 {
			continue
		}
		status := entry[:2]
		paths = append(paths, entry[3:])
		if (status[0] == 'R' || status[0] == 'C' || status[1] == 'R' || status[1] == 'C') && i+1 < len(fields) && fields[i+1] != "" {
			i++
			paths = append(paths, fields[i])
		}
	}
	return paths, nil
}

func (c Client) UpdateIndexRefresh(ctx context.Context, dir string) error {
	_, err := c.output(ctx, dir, "update-index", "-q", "--refresh")
	return err
}

func (c Client) ReadTreeMergeUpdate(ctx context.Context, dir, oldSHA, newSHA string) error {
	_, err := c.output(ctx, dir, "-c", "submodule.recurse=false", "read-tree", "-m", "-u", oldSHA, newSHA)
	return err
}

func splitNUL(out string) []string {
	parts := strings.Split(out, "\x00")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			result = append(result, part)
		}
	}
	return result
}

func (c Client) output(ctx context.Context, dir string, args ...string) (string, error) {
	path := c.Path
	if path == "" {
		path = "git"
	}
	cmd := exec.CommandContext(ctx, path, append([]string{"-C", dir}, args...)...)
	cmd.Env = repositoryEnvironment()
	var output strings.Builder
	cmd.Stdout, cmd.Stderr = &output, &output
	err := c.run(ctx, cmd)
	b := output.String()
	if err != nil {
		text := strings.TrimSpace(b)
		if text != "" {
			return "", fmt.Errorf("git %s: %s: %w", strings.Join(args, " "), text, err)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return b, nil
}

// CleanCheckout makes a checkout its HEAD's tree: it resets the index and
// the work tree, then removes everything Git does not track, ignored files
// included, but the keep paths (plain paths relative to the checkout,
// already validated). It returns what it removed, as Git names it: a
// directory once, with a trailing slash.
func (c Client) CleanCheckout(ctx context.Context, dir string, keep []string) ([]string, error) {
	if _, err := c.output(ctx, dir, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "reset", "-q", "--hard"); err != nil {
		return nil, err
	}
	out, err := c.output(ctx, dir, CleanArgs(keep)...)
	if err != nil {
		return nil, err
	}
	return ParseCleanOutput(out), nil
}

// RemoveWorktree removes a worktree of the repository at repoRoot with
// everything in it, untracked and ignored files included (even when
// locked), then prunes the repository's worktree records.
func (c Client) RemoveWorktree(ctx context.Context, repoRoot, path string) error {
	if strings.TrimSpace(repoRoot) == "" || strings.TrimSpace(path) == "" {
		return fmt.Errorf("repository root and worktree path are required")
	}
	if _, err := c.output(ctx, repoRoot, "worktree", "remove", "--force", "--force", path); err != nil {
		return err
	}
	_, err := c.output(ctx, repoRoot, "worktree", "prune")
	return err
}

// PruneWorktrees drops the repository's records of worktrees whose
// directories are gone.
func (c Client) PruneWorktrees(ctx context.Context, repoRoot string) error {
	_, err := c.output(ctx, repoRoot, "worktree", "prune")
	return err
}

// CleanArgs are the arguments of the git clean that removes what a checkout
// does not track but the keep paths, each anchored at the checkout root.
func CleanArgs(keep []string) []string {
	args := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.quotePath=false", "clean", "-ffdx"}
	for _, p := range keep {
		args = append(args, "-e", "/"+p)
	}
	return args
}

// ParseCleanOutput reads the paths git clean reports removing.
func ParseCleanOutput(out string) []string {
	removed := []string{}
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "Removing "); ok && p != "" {
			removed = append(removed, p)
		}
	}
	return removed
}
