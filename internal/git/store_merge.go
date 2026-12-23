package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// MergeConflictError describes a refused trial. No refs or checkouts were changed.
type MergeConflictError struct{ Files, Commits []string }

func (e *MergeConflictError) Error() string {
	return fmt.Sprintf("merge conflicts in %s; target commits since revision base: %s; rebase onto the target and request again", strings.Join(e.Files, ", "), strings.Join(e.Commits, "; "))
}

type StoreMergeResult struct{ Commit, Tree string }

const mergeConflictCommitLimit = 10

func (c Client) mergeConflict(ctx context.Context, dir, base, target string, files []string) error {
	rangeSpec := base + ".." + target
	log, err := c.output(ctx, dir, "log", "--date-order", "--max-count="+strconv.Itoa(mergeConflictCommitLimit), "--format=%h %s", rangeSpec)
	if err != nil {
		return err
	}
	countText, err := c.output(ctx, dir, "rev-list", "--count", rangeSpec)
	if err != nil {
		return err
	}
	count, err := strconv.Atoi(strings.TrimSpace(countText))
	if err != nil {
		return err
	}
	var commits []string
	if strings.TrimSpace(log) != "" {
		commits = strings.Split(strings.TrimSpace(log), "\n")
	}
	if more := count - len(commits); more > 0 {
		commits = append(commits, fmt.Sprintf("... %d more target commits", more))
	}
	return &MergeConflictError{Files: files, Commits: commits}
}

// mergeTree uses a config-free bare repository with the store's object directory.
// Attributes come from the fenced target, not the bare repository's HEAD. No
// configured external drivers, filters, hooks or renormalization are available.
func (c Client) mergeTree(ctx context.Context, dir, base, input, target, attributes string) (string, []string, error) {
	for _, sha := range []string{base, input, target, attributes} {
		if !ValidCommitSHA(sha) {
			return "", nil, errors.New("full merge object IDs required")
		}
	}
	objects, err := c.output(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", nil, err
	}
	temp, err := os.MkdirTemp("", "wi-merge-*")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(temp)
	path := c.Path
	if path == "" {
		path = "git"
	}
	env := []string{}
	for _, entry := range repositoryEnvironment() {
		if !strings.HasPrefix(entry, "GIT_CONFIG") && !strings.HasPrefix(entry, "GIT_ATTR") && !strings.HasPrefix(entry, "GIT_TEMPLATE") {
			env = append(env, entry)
		}
	}
	env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ATTR_NOSYSTEM=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1")
	init := exec.CommandContext(ctx, path, "init", "--bare", "--template=", temp)
	init.Env = env
	if out, err := init.CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("initialize merge repository: %w: %s", err, out)
	}
	env = append(env, "GIT_OBJECT_DIRECTORY="+strings.TrimSpace(objects))
	cmd := exec.CommandContext(ctx, path, "--git-dir="+filepath.Clean(temp), "--attr-source="+attributes, "-c", "core.attributesFile="+os.DevNull, "merge-tree", "--write-tree", "--name-only", "-z", "--merge-base="+base, target, input)
	cmd.Env = env
	out, err := cmd.Output()
	fields := strings.Split(string(out), "\x00")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && len(fields) > 1 {
			files := []string{}
			for _, p := range fields[1:] {
				if p == "" {
					break
				}
				files = append(files, p)
			}
			return "", files, nil
		}
		return "", nil, fmt.Errorf("store merge-tree: %w", err)
	}
	if len(fields) == 0 || !ValidCommitSHA(fields[0]) {
		return "", nil, errors.New("invalid merge-tree result")
	}
	return fields[0], nil, nil
}

// TrialMerge checks a revision without publishing refs or creating commits.
func (c Client) TrialMerge(ctx context.Context, dir, base, input, target string) error {
	_, files, err := c.mergeTree(ctx, dir, base, input, target, target)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}
	return c.mergeConflict(ctx, dir, base, target, files)
}

// TrialMergeMode follows the same replay policy as publication. Any created
// commits remain unreachable. A checkpoint's parent is its captured ordinary HEAD.
func (c Client) TrialMergeMode(ctx context.Context, dir, base, input, target string, keep bool) error {
	if !keep {
		return c.TrialMerge(ctx, dir, base, input, target)
	}
	head, err := c.RevParse(ctx, dir, input+"^")
	if err != nil {
		return err
	}
	_, err = c.StoreMerge(ctx, dir, base, input, head, target, true, "trial merge")
	return err
}

// StoreMerge builds integration objects only. The private input snapshot is
// never used as an ordinary parent. Keep mode refuses all non-linear history.
// It replays the commits of head, then what input holds beyond them: input may
// have been taken on an earlier HEAD.
func (c Client) StoreMerge(ctx context.Context, dir, base, input, head, target string, keep bool, message string) (StoreMergeResult, error) {
	conflict := func(files []string) error {
		return c.mergeConflict(ctx, dir, base, target, files)
	}
	targetTree, err := c.ReviewTree(ctx, dir, target)
	if err != nil {
		return StoreMergeResult{}, err
	}
	current, tree := target, targetTree
	if !keep {
		var files []string
		tree, files, err = c.mergeTree(ctx, dir, base, input, target, target)
		if err != nil {
			return StoreMergeResult{}, err
		}
		if len(files) > 0 {
			return StoreMergeResult{}, conflict(files)
		}
		if tree != targetTree {
			current, err = c.SquashCommit(ctx, dir, tree, target, message)
		}
		return StoreMergeResult{Commit: current, Tree: tree}, err
	}
	list, err := c.output(ctx, dir, "rev-list", "--reverse", "--topo-order", base+".."+head, "^"+target)
	if err != nil {
		return StoreMergeResult{}, err
	}
	merges, err := c.output(ctx, dir, "rev-list", "--min-parents=2", base+".."+head, "^"+target)
	if err != nil {
		return StoreMergeResult{}, err
	}
	if ids := strings.Fields(merges); len(ids) > 0 {
		return StoreMergeResult{}, fmt.Errorf("keep commits requires linear history; merge commit %s is unsupported", ids[0])
	}
	commits := strings.Fields(list)
	// Replay the snapshot only if head lacks some of it.
	headTree, err := c.ReviewTree(ctx, dir, head)
	if err != nil {
		return StoreMergeResult{}, err
	}
	inputTree, err := c.ReviewTree(ctx, dir, input)
	if err != nil {
		return StoreMergeResult{}, err
	}
	snapshot := inputTree != headTree
	if snapshot {
		commits = append(commits, input)
	}
	for _, commit := range commits {
		parents, err := c.output(ctx, dir, "show", "-s", "--format=%P", commit)
		if err != nil {
			return StoreMergeResult{}, err
		}
		p := strings.Fields(parents)
		if len(p) != 1 {
			return StoreMergeResult{}, fmt.Errorf("keep commits requires linear history; commit %s has %d parents", commit, len(p))
		}
	}
	for _, commit := range commits {
		before := commit + "^"
		if snapshot && commit == input {
			before = head
		}
		parent, err := c.output(ctx, dir, "rev-parse", before)
		if err != nil {
			return StoreMergeResult{}, err
		}
		merged, files, err := c.mergeTree(ctx, dir, strings.TrimSpace(parent), commit, current, target)
		if err != nil {
			return StoreMergeResult{}, err
		}
		if len(files) > 0 {
			return StoreMergeResult{}, conflict(files)
		}
		if merged == tree {
			originalTree, err := c.ReviewTree(ctx, dir, commit)
			if err != nil {
				return StoreMergeResult{}, err
			}
			parentTree, err := c.ReviewTree(ctx, dir, strings.TrimSpace(parent))
			if err != nil {
				return StoreMergeResult{}, err
			}
			if originalTree != parentTree {
				continue
			} // Became empty on replay.
			// Initially empty commits retain their author and message.
		}
		// Preserve original objects when replay changes neither parent nor tree.
		if strings.TrimSpace(parent) == current && commit != input {
			current = commit
			tree = merged
			continue
		}
		current, err = c.replayCommit(ctx, dir, merged, current, commit, snapshot && commit == input)
		if err != nil {
			return StoreMergeResult{}, err
		}
		tree = merged
	}
	return StoreMergeResult{Commit: current, Tree: tree}, nil
}
func (c Client) replayCommit(ctx context.Context, dir, tree, parent, original string, snapshot bool) (string, error) {
	meta, err := c.output(ctx, dir, "show", "-s", "--format=%an%x00%ae%x00%aI%x00%B", original)
	if err != nil {
		return "", err
	}
	parts := strings.SplitN(meta, "\x00", 4)
	if len(parts) != 4 {
		return "", errors.New("invalid replay metadata")
	}
	message := parts[3]
	if snapshot {
		message = "wi: uncommitted changes at merge\n"
	}
	path := c.Path
	if path == "" {
		path = "git"
	}
	cmd := exec.CommandContext(ctx, path, "-C", dir, "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "commit-tree", tree, "-p", parent)
	env := repositoryEnvironment()
	for _, key := range []string{"GIT_AUTHOR_NAME=", "GIT_AUTHOR_EMAIL=", "GIT_AUTHOR_DATE="} {
		filtered := env[:0]
		for _, e := range env {
			if !strings.HasPrefix(e, key) {
				filtered = append(filtered, e)
			}
		}
		env = filtered
	}
	cmd.Env = append(env, "GIT_AUTHOR_NAME="+parts[0], "GIT_AUTHOR_EMAIL="+parts[1], "GIT_AUTHOR_DATE="+parts[2])
	cmd.Stdin = strings.NewReader(message)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("replay commit: %w: %s", err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// PublishMergeRefs atomically fences both branches, including no-op updates.
func (c Client) PublishMergeRefs(ctx context.Context, dir, sourceRef, sourceOld, targetRef, targetOld, result string) error {
	for _, sha := range []string{sourceOld, targetOld, result} {
		if !ValidCommitSHA(sha) {
			return errors.New("full merge object IDs required")
		}
	}
	for _, ref := range []string{sourceRef, targetRef} {
		if !strings.HasPrefix(ref, "refs/heads/") || strings.ContainsAny(ref, "\x00\r\n\t ") {
			return errors.New("invalid merge branch ref")
		}
	}
	path := c.Path
	if path == "" {
		path = "git"
	}
	cmd := exec.CommandContext(ctx, path, "-C", dir, "update-ref", "-m", "wi merge", "--stdin")
	cmd.Env = repositoryEnvironment()
	cmd.Stdin = strings.NewReader(fmt.Sprintf("start\nupdate %s %s %s\nupdate %s %s %s\nprepare\ncommit\n", sourceRef, result, sourceOld, targetRef, result, targetOld))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("publish merge refs: %w: %s", err, out)
	}
	return nil
}

// ReviewPatchEqual compares complete binary patches with no external diff or
// text conversion, ignoring text hunk positions and base blob identities.
func (c Client) ReviewPatchEqual(ctx context.Context, dir, base, input, target, result string) (bool, error) {
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--binary", "--full-index", "--no-renames", "--no-color", "--unified=0"}
	a, err := c.output(ctx, dir, append(args, base, input)...)
	if err != nil {
		return false, err
	}
	b, err := c.output(ctx, dir, append(args, target, result)...)
	// Blob IDs and hunk positions describe the base, not the reviewed edit.
	// Binary patches retain their literal data and compare exactly.
	normalize := func(patch string) string {
		lines := []string{}
		for _, line := range strings.Split(patch, "\n") {
			if strings.HasPrefix(line, "index ") || strings.HasPrefix(line, "@@ ") {
				continue
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n")
	}
	return normalize(a) == normalize(b), err
}

// TrivialRebase tells whether tree is exactly the change from base to
// commit replayed onto onto, the way Gerrit recognizes a trivial rebase:
// the three-way merge is clean and gives that tree.
func (c Client) TrivialRebase(ctx context.Context, dir, base, commit, onto, tree string) (bool, error) {
	got, conflicts, err := c.mergeTree(ctx, dir, base, commit, onto, onto)
	if err != nil {
		return false, err
	}
	return len(conflicts) == 0 && got == tree, nil
}
