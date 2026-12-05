package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Exchange between the owned store and a slot that holds its own clone. The
// store side runs here, on the daemon's host, with hooks, automatic
// maintenance and replace objects off. Everything that comes from a slot
// arrives as a bundle, is fetched with object checks into refs of the
// item's quarantine namespace only, and is validated before any branch
// moves.

// ExportSnapshotRef is the only ref an export bundle may carry: the slot's
// snapshot commit, whose single parent is the slot's branch head.
const ExportSnapshotRef = "refs/wi/export/snapshot"

// MaxExportBundle bounds an export read from a slot.
var MaxExportBundle int64 = 512 << 20

// SlotRefs names an item's refs for one claim generation.
type SlotRefs struct{ Prefix string }

// SlotNamespace is refs/wi/slot/ITEM/GENERATION.
func SlotNamespace(item string, generation uint64) SlotRefs {
	return SlotRefs{Prefix: "refs/wi/slot/" + item + "/" + strconv.FormatUint(generation, 10)}
}

// Head is the slot's branch head as last exported.
func (r SlotRefs) Head() string { return r.Prefix + "/head" }

// Snapshot is the working tree as last exported.
func (r SlotRefs) Snapshot() string { return r.Prefix + "/snapshot" }

// Base is the store head the slot is known to contain: the last one it
// exported or imported. An export moves the item's branch only from it.
func (r SlotRefs) Base() string { return r.Prefix + "/base" }

func storeArgs(store string, args ...string) []string {
	return append([]string{"--git-dir", store, "-c", "core.hooksPath=" + os.DevNull, "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "fetch.writeCommitGraph=false"}, args...)
}

func (c Client) storeCommand(ctx context.Context, store string, stdin io.Reader, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, c.Executable(), storeArgs(store, args...)...)
	cmd.Env = append(repositoryEnvironment(), "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = stdin
	var stderr limitedReviewBuffer
	stderr.limit = 64 << 10
	cmd.Stdout, cmd.Stderr = stdout, &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := ""
		for i := 0; i < len(args); i++ {
			if args[i] == "-c" {
				i++
				continue
			}
			name = args[i]
			break
		}
		return fmt.Errorf("git %s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (c Client) storeOutput(ctx context.Context, store string, args ...string) (string, error) {
	var out limitedReviewBuffer
	out.limit = 8 << 20
	err := c.storeCommand(ctx, store, nil, &out, args...)
	return strings.TrimSpace(out.String()), err
}

// StoreRef resolves a ref of the store to a commit, or "" when it is absent.
func (c Client) StoreRef(ctx context.Context, store, ref string) (string, error) {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, c.Executable(), storeArgs(store, "rev-parse", "--verify", "-q", ref+"^{commit}")...)
	cmd.Env = repositoryEnvironment()
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", nil
		}
		return "", fmt.Errorf("resolve %s: %w", ref, err)
	}
	return strings.TrimSpace(out.String()), nil
}

// StoreHasCommits returns the commits among shas that the store has.
func (c Client) StoreHasCommits(ctx context.Context, store string, shas []string) (map[string]bool, error) {
	has := map[string]bool{}
	var input strings.Builder
	for _, sha := range shas {
		if ValidCommitSHA(sha) {
			input.WriteString(sha + "\n")
		}
	}
	if input.Len() == 0 {
		return has, nil
	}
	var out limitedReviewBuffer
	out.limit = 8 << 20
	if err := c.storeCommand(ctx, store, strings.NewReader(input.String()), &out, "cat-file", "--batch-check=%(objectname) %(objecttype)"); err != nil {
		return nil, err
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if sha, kind, ok := strings.Cut(strings.TrimSpace(line), " "); ok && kind == "commit" {
			has[sha] = true
		}
	}
	return has, nil
}

// BundleForSlot writes a bundle of the store's refs to w, leaving out what
// is reachable from have (commits the slot reports holding; those the store
// does not know are ignored). It reports false and writes nothing when the
// slot already has every commit the refs name.
func (c Client) BundleForSlot(ctx context.Context, store string, refs []string, have []string, w io.Writer) (bool, error) {
	known, err := c.StoreHasCommits(ctx, store, have)
	if err != nil {
		return false, err
	}
	args := []string{}
	for _, ref := range refs {
		if !strings.HasPrefix(ref, "refs/") {
			return false, fmt.Errorf("bundle needs full ref names, not %q", ref)
		}
		args = append(args, ref)
	}
	for sha := range known {
		args = append(args, "^"+sha)
	}
	count, err := c.storeOutput(ctx, store, append([]string{"rev-list", "--count"}, args...)...)
	if err != nil {
		return false, err
	}
	if count == "0" {
		return false, nil
	}
	return true, c.storeCommand(ctx, store, nil, w, append([]string{"bundle", "create", "-q", "-"}, args...)...)
}

// ExportedSnapshot is what a slot's export bundle gave the store.
type ExportedSnapshot struct {
	Head, Snapshot string
	// Time is the snapshot's committer time: when the slot was exported.
	Time time.Time
}

// FetchSlotExport validates an export bundle from a slot and fetches it into
// the item's quarantine refs, and nowhere else. The bundle must carry exactly
// ExportSnapshotRef, a commit with one parent: the slot's head. Its
// prerequisites must be in the store. Objects are checked as they arrive.
func (c Client) FetchSlotExport(ctx context.Context, store, bundle string, refs SlotRefs) (ExportedSnapshot, error) {
	var result ExportedSnapshot
	info, err := os.Stat(bundle)
	if err != nil {
		return result, err
	}
	if info.Size() > MaxExportBundle {
		return result, fmt.Errorf("export bundle exceeds %d bytes", MaxExportBundle)
	}
	heads, err := c.storeOutput(ctx, store, "bundle", "list-heads", bundle)
	if err != nil {
		return result, fmt.Errorf("read export bundle: %w", err)
	}
	lines := strings.Split(heads, "\n")
	if len(lines) != 1 {
		return result, fmt.Errorf("export bundle must carry only %s, it carries %d refs", ExportSnapshotRef, len(lines))
	}
	sha, ref, ok := strings.Cut(lines[0], " ")
	if !ok || ref != ExportSnapshotRef || !ValidCommitSHA(sha) {
		return result, fmt.Errorf("export bundle carries %q, not %s", lines[0], ExportSnapshotRef)
	}
	if _, err := c.storeOutput(ctx, store, "bundle", "verify", "-q", bundle); err != nil {
		return result, fmt.Errorf("export bundle does not apply to the store: %w", err)
	}
	// Fetched into a ref of its own, so that a refused snapshot never
	// replaces the latest accepted export.
	incoming := refs.Prefix + "/incoming"
	defer func() { _ = c.DeleteStoreRef(context.WithoutCancel(ctx), store, incoming) }()
	if _, err := c.storeOutput(ctx, store, "-c", "transfer.fsckObjects=true", "-c", "fetch.fsckObjects=true", "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--no-auto-gc", "--no-auto-maintenance", "--quiet", bundle, "+"+ExportSnapshotRef+":"+incoming); err != nil {
		return result, fmt.Errorf("fetch export bundle: %w", err)
	}
	fetched, err := c.StoreRef(ctx, store, incoming)
	if err != nil {
		return result, err
	}
	if fetched != sha {
		return result, fmt.Errorf("export bundle snapshot %s did not arrive", sha)
	}
	parents, err := c.storeOutput(ctx, store, "rev-list", "--parents", "--max-count=1", sha)
	if err != nil {
		return result, err
	}
	fields := strings.Fields(parents)
	if len(fields) != 2 || fields[0] != sha || !ValidCommitSHA(fields[1]) {
		return result, fmt.Errorf("export snapshot %s must have exactly one parent", sha)
	}
	stamp, err := c.storeOutput(ctx, store, "show", "-s", "--format=%ct", sha)
	if err != nil {
		return result, err
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return result, fmt.Errorf("export snapshot time: %w", err)
	}
	result = ExportedSnapshot{Head: fields[1], Snapshot: sha, Time: time.Unix(seconds, 0).UTC()}
	if err := c.UpdateStoreRefs(ctx, store, []RefUpdate{{Ref: refs.Head(), New: result.Head}, {Ref: refs.Snapshot(), New: result.Snapshot}}); err != nil {
		return result, err
	}
	return result, nil
}

// RefUpdate moves Ref to New, only from Old when Old is set. Old "absent"
// requires that the ref does not exist.
type RefUpdate struct{ Ref, New, Old string }

const RefAbsent = "absent"

// UpdateStoreRefs applies updates in one transaction: all or none.
func (c Client) UpdateStoreRefs(ctx context.Context, store string, updates []RefUpdate) error {
	var input strings.Builder
	input.WriteString("start\n")
	for _, u := range updates {
		if !strings.HasPrefix(u.Ref, "refs/") || strings.ContainsAny(u.Ref, " \n\x00") || !ValidCommitSHA(u.New) {
			return fmt.Errorf("invalid ref update %q", u.Ref)
		}
		switch {
		case u.Old == RefAbsent:
			fmt.Fprintf(&input, "create %s %s\n", u.Ref, u.New)
		case u.Old != "":
			if !ValidCommitSHA(u.Old) {
				return fmt.Errorf("invalid expected value for %s", u.Ref)
			}
			fmt.Fprintf(&input, "update %s %s %s\n", u.Ref, u.New, u.Old)
		default:
			fmt.Fprintf(&input, "update %s %s\n", u.Ref, u.New)
		}
	}
	input.WriteString("prepare\ncommit\n")
	return c.storeCommand(ctx, store, strings.NewReader(input.String()), io.Discard, "update-ref", "--stdin")
}

// DeleteStoreRefs removes refs under prefix, which must be a slot namespace.
func (c Client) DeleteStoreRefs(ctx context.Context, store string, refs SlotRefs) error {
	if !strings.HasPrefix(refs.Prefix, "refs/wi/slot/") {
		return fmt.Errorf("refusing to delete refs outside a slot namespace")
	}
	listed, err := c.storeOutput(ctx, store, "for-each-ref", "--format=%(refname)", refs.Prefix+"/")
	if err != nil || listed == "" {
		return err
	}
	var input strings.Builder
	for _, ref := range strings.Split(listed, "\n") {
		fmt.Fprintf(&input, "delete %s\n", ref)
	}
	return c.storeCommand(ctx, store, strings.NewReader(input.String()), io.Discard, "update-ref", "--stdin")
}

// SnapshotChanges lists the paths that differ between an exported head and
// its snapshot: the slot's uncommitted changes at that export.
func (c Client) SnapshotChanges(ctx context.Context, store, head, snapshot string) ([]string, error) {
	if !ValidCommitSHA(head) || !ValidCommitSHA(snapshot) {
		return nil, fmt.Errorf("full object IDs required")
	}
	out, err := c.storeOutput(ctx, store, "diff-tree", "-r", "--no-commit-id", "--name-only", "-z", "--no-renames", head, snapshot)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// DeleteStoreRef removes one ref of a slot namespace.
func (c Client) DeleteStoreRef(ctx context.Context, store, ref string) error {
	if !strings.HasPrefix(ref, "refs/wi/slot/") {
		return fmt.Errorf("refusing to delete a ref outside a slot namespace")
	}
	return c.storeCommand(ctx, store, nil, io.Discard, "update-ref", "-d", ref)
}

// CommitTime is a commit's committer time.
func (c Client) CommitTime(ctx context.Context, store, commit string) (time.Time, error) {
	stamp, err := c.storeOutput(ctx, store, "show", "-s", "--format=%ct", commit)
	if err != nil {
		return time.Time{}, err
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("commit time: %w", err)
	}
	return time.Unix(seconds, 0).UTC(), nil
}
