package git

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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
	return c.storeCommandEnv(ctx, store, nil, stdin, stdout, args...)
}

func (c Client) storeCommandEnv(ctx context.Context, store string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, c.Executable(), storeArgs(store, args...)...)
	cmd.Env = append(append(repositoryEnvironment(), "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0"), env...)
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
	var stderr limitedReviewBuffer
	stderr.limit = 64 << 10
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", nil
		}
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return "", fmt.Errorf("resolve %s: %w: %s", ref, err, detail)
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

// SlotBundle is what a bundle for a slot carries: the store's refs, minus
// what the slot reports holding.
type SlotBundle struct{ args []string }

// PlanSlotBundle decides what a bundle of the store's refs for a slot
// carries, leaving out what is reachable from have (commits the slot reports
// holding; those the store does not know are ignored). It reports false when
// the slot already has every commit the refs name.
func (c Client) PlanSlotBundle(ctx context.Context, store string, refs []string, have []string) (SlotBundle, bool, error) {
	known, err := c.StoreHasCommits(ctx, store, have)
	if err != nil {
		return SlotBundle{}, false, err
	}
	args := []string{}
	for _, ref := range refs {
		if !strings.HasPrefix(ref, "refs/") {
			return SlotBundle{}, false, fmt.Errorf("bundle needs full ref names, not %q", ref)
		}
		args = append(args, ref)
	}
	for sha := range known {
		args = append(args, "^"+sha)
	}
	count, err := c.storeOutput(ctx, store, append([]string{"rev-list", "--count"}, args...)...)
	if err != nil {
		return SlotBundle{}, false, err
	}
	return SlotBundle{args: args}, count != "0", nil
}

// WriteSlotBundle streams a planned bundle to w as Git writes it: nothing
// of it is held in the daemon's memory.
func (c Client) WriteSlotBundle(ctx context.Context, store string, bundle SlotBundle, w io.Writer) error {
	if len(bundle.args) == 0 {
		return fmt.Errorf("empty slot bundle")
	}
	return c.storeCommand(ctx, store, nil, w, append([]string{"bundle", "create", "-q", "-"}, bundle.args...)...)
}

// BundleForSlot plans and writes a bundle for a slot to w. It reports false
// and writes nothing when the slot already has every commit the refs name.
func (c Client) BundleForSlot(ctx context.Context, store string, refs []string, have []string, w io.Writer) (bool, error) {
	bundle, needed, err := c.PlanSlotBundle(ctx, store, refs, have)
	if err != nil || !needed {
		return false, err
	}
	return true, c.WriteSlotBundle(ctx, store, bundle, w)
}

// ExportedSnapshot is what a slot's export bundle gave the store.
type ExportedSnapshot struct {
	Head, Snapshot string
	// Time is when the daemon received the export, recorded by the store
	// (the snapshot's own dates are the slot's to choose).
	Time time.Time
	// Bytes are the packs the export added to the store, counted against
	// the item's export budget.
	Bytes int64
}

// Received names a tag object the daemon writes on accepting an export: it
// points at the snapshot and its tagger date is the daemon's receive time.
func (r SlotRefs) Received() string { return r.Prefix + "/received" }

// maxBundleHeader bounds the header lines of an export bundle.
const maxBundleHeader = 1 << 20

// FetchSlotExport validates an export bundle from a slot and fetches it into
// the item's quarantine refs, and nowhere else. The bundle must carry exactly
// ExportSnapshotRef, a commit with one parent: the slot's head. Its
// prerequisites must be in the store.
//
// Its objects never enter the store's object database before they are
// accepted: the pack is indexed with `index-pack --strict` (object checks
// that do not depend on whether this Git checks objects when fetching from a
// bundle) into a temporary object directory inside the store, with the store
// as an alternate, as Git quarantines a push. Only once every check passed
// are its packs moved into the store and the refs set. A refused export
// leaves nothing behind.
func (c Client) FetchSlotExport(ctx context.Context, store, bundle string, refs SlotRefs) (ExportedSnapshot, error) {
	var result ExportedSnapshot
	q, err := c.quarantineBundle(ctx, store, bundle, ExportSnapshotRef)
	if err != nil {
		return result, err
	}
	defer q.close()
	sha := q.sha
	parents, err := q.run("rev-list", "--parents", "--max-count=1", sha)
	if err != nil {
		return result, err
	}
	fields := strings.Fields(parents)
	if len(fields) != 2 || fields[0] != sha || !ValidCommitSHA(fields[1]) {
		return result, fmt.Errorf("export snapshot %s must have exactly one parent", sha)
	}
	// Everything the snapshot reaches is either new and checked, or already
	// the store's.
	if _, err := q.run("rev-list", "--objects", "--quiet", sha, "--not", "--all"); err != nil {
		return result, fmt.Errorf("export snapshot %s is not connected: %w", sha, err)
	}
	size, err := acceptWithinBudget(store, q.dir, q.objects, refs, time.Now().UTC())
	if err != nil {
		return result, err
	}
	received := time.Now().UTC().Truncate(time.Second)
	tag, err := c.writeReceivedTag(ctx, store, sha, received)
	if err != nil {
		return result, err
	}
	result = ExportedSnapshot{Head: fields[1], Snapshot: sha, Time: received, Bytes: size}
	if err := c.UpdateStoreRefs(ctx, store, []RefUpdate{{Ref: refs.Head(), New: result.Head}, {Ref: refs.Snapshot(), New: result.Snapshot}, {Ref: refs.Received(), New: tag}}); err != nil {
		return result, err
	}
	return result, nil
}

// ExportCommitRef is the only ref a commit bundle from a slot may carry: the
// one commit the slot was asked for.
const ExportCommitRef = "refs/wi/export/commit"

// PinRef is the private ref that keeps a commit an item starts from
// reachable in the store.
func PinRef(commit string) string { return "refs/wi/pins/" + commit }

// FetchSlotCommit validates a bundle from a slot that carries commit, and
// only it, as ExportCommitRef, and keeps commit in the store under its pin
// ref, which it creates and never moves. Its objects are checked in
// quarantine and counted against the budget of the item whose slot sent
// them, as an export's are; a refused bundle leaves nothing behind.
func (c Client) FetchSlotCommit(ctx context.Context, store, bundle string, refs SlotRefs, commit string) error {
	if !ValidCommitSHA(commit) {
		return fmt.Errorf("a full commit ID is required, not %q", commit)
	}
	q, err := c.quarantineBundle(ctx, store, bundle, ExportCommitRef)
	if err != nil {
		return err
	}
	defer q.close()
	if q.sha != commit {
		return fmt.Errorf("commit bundle carries %s, not %s", q.sha, commit)
	}
	if _, err := q.run("rev-list", "--objects", "--quiet", commit, "--not", "--all"); err != nil {
		return fmt.Errorf("commit %s is not connected: %w", commit, err)
	}
	if _, err := acceptWithinBudget(store, q.dir, q.objects, refs, time.Now().UTC()); err != nil {
		return err
	}
	// A pin made meanwhile for the same commit is as good.
	return c.KeepCommit(ctx, store, PinRef(commit), commit)
}

// bundleQuarantine is a bundle from a slot indexed into a temporary object
// directory inside the store, with the store as an alternate, as Git
// quarantines a push. Its objects enter the store only through
// acceptWithinBudget.
type bundleQuarantine struct {
	sha, dir, objects string
	run               func(args ...string) (string, error)
}

func (q *bundleQuarantine) close() { os.RemoveAll(q.dir) }

// quarantineBundle checks that bundle carries exactly ref, a commit, and
// applies to the store, then indexes its pack with `index-pack --strict`
// (object checks that do not depend on whether this Git checks objects when
// fetching from a bundle) into a quarantine.
func (c Client) quarantineBundle(ctx context.Context, store, bundle, ref string) (*bundleQuarantine, error) {
	info, err := os.Stat(bundle)
	if err != nil {
		return nil, err
	}
	if info.Size() > MaxExportBundle {
		return nil, fmt.Errorf("export bundle exceeds %d bytes", MaxExportBundle)
	}
	heads, err := c.storeOutput(ctx, store, "bundle", "list-heads", bundle)
	if err != nil {
		return nil, fmt.Errorf("read export bundle: %w", err)
	}
	lines := strings.Split(heads, "\n")
	if len(lines) != 1 {
		return nil, fmt.Errorf("export bundle must carry only %s, it carries %d refs", ref, len(lines))
	}
	sha, carried, ok := strings.Cut(lines[0], " ")
	if !ok || carried != ref || !ValidCommitSHA(sha) {
		return nil, fmt.Errorf("export bundle carries %q, not %s", lines[0], ref)
	}
	if _, err := c.storeOutput(ctx, store, "bundle", "verify", "-q", bundle); err != nil {
		return nil, fmt.Errorf("export bundle does not apply to the store: %w", err)
	}
	objects, err := c.storeObjectDirectory(ctx, store)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(objects, "wi-incoming-")
	if err != nil {
		return nil, fmt.Errorf("export quarantine: %w", err)
	}
	q := &bundleQuarantine{sha: sha, dir: dir, objects: objects}
	if err := os.Mkdir(filepath.Join(dir, "pack"), 0o755); err != nil {
		q.close()
		return nil, fmt.Errorf("export quarantine: %w", err)
	}
	// GIT_QUARANTINE_PATH makes Git refuse any ref update while objects are
	// only in the quarantine.
	env := []string{"GIT_OBJECT_DIRECTORY=" + dir, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + objects, "GIT_QUARANTINE_PATH=" + dir}
	q.run = func(args ...string) (string, error) {
		var out limitedReviewBuffer
		out.limit = 8 << 20
		err := c.storeCommandEnv(ctx, store, env, nil, &out, args...)
		return strings.TrimSpace(out.String()), err
	}
	if err := c.indexBundlePack(ctx, store, bundle, env); err != nil {
		q.close()
		return nil, fmt.Errorf("fetch export bundle: %w", err)
	}
	if kind, err := q.run("cat-file", "-t", sha); err != nil || kind != "commit" {
		q.close()
		return nil, fmt.Errorf("export bundle commit %s did not arrive", sha)
	}
	return q, nil
}

// storeObjectDirectory is the store's object directory, absolute.
func (c Client) storeObjectDirectory(ctx context.Context, store string) (string, error) {
	objects, err := c.storeOutput(ctx, store, "rev-parse", "--git-path", "objects")
	if err != nil {
		return "", err
	}
	return filepath.Abs(objects)
}

// indexBundlePack feeds the pack after a bundle's header to index-pack.
func (c Client) indexBundlePack(ctx context.Context, store, bundle string, env []string) error {
	file, err := os.Open(bundle)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReader(io.LimitReader(file, MaxExportBundle))
	read := 0
	for first := true; ; first = false {
		line, err := reader.ReadString('\n')
		read += len(line)
		if err != nil || read > maxBundleHeader {
			return fmt.Errorf("malformed bundle header")
		}
		if first && line != "# v2 git bundle\n" && line != "# v3 git bundle\n" {
			return fmt.Errorf("not a bundle")
		}
		if line == "\n" {
			break
		}
	}
	return c.storeCommandEnv(ctx, store, env, reader, io.Discard, "index-pack", "--stdin", "--fix-thin", "--strict")
}

// migrateQuarantine moves accepted packs into the store, each index after
// its pack, so that no reader sees an index whose pack is missing.
func migrateQuarantine(quarantine, objects string) error {
	entries, err := os.ReadDir(filepath.Join(quarantine, "pack"))
	if err != nil {
		return err
	}
	rank := func(name string) int {
		switch filepath.Ext(name) {
		case ".pack":
			return 0
		case ".idx":
			return 2
		default:
			return 1
		}
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), "pack-") {
			names = append(names, entry.Name())
		}
	}
	sort.SliceStable(names, func(i, j int) bool { return rank(names[i]) < rank(names[j]) })
	for _, name := range names {
		target := filepath.Join(objects, "pack", name)
		if _, err := os.Lstat(target); err == nil {
			continue // the store already has this pack
		}
		if err := os.Rename(filepath.Join(quarantine, "pack", name), target); err != nil {
			return err
		}
	}
	return nil
}

// writeReceivedTag records when the daemon accepted snapshot.
func (c Client) writeReceivedTag(ctx context.Context, store, snapshot string, at time.Time) (string, error) {
	body := fmt.Sprintf("object %s\ntype commit\ntag wi-export\ntagger Wi <wi@localhost> %d +0000\n\nreceived by wi\n", snapshot, at.Unix())
	var out limitedReviewBuffer
	out.limit = 4 << 10
	if err := c.storeCommand(ctx, store, strings.NewReader(body), &out, "mktag"); err != nil {
		return "", err
	}
	tag := strings.TrimSpace(out.String())
	if !ValidCommitSHA(tag) {
		return "", fmt.Errorf("mktag returned %q", tag)
	}
	return tag, nil
}

// SlotExportTime is when the daemon received the export whose snapshot is
// snapshot. An export recorded before receive times were kept falls back to
// the snapshot's committer time.
func (c Client) SlotExportTime(ctx context.Context, store string, refs SlotRefs, snapshot string) (time.Time, error) {
	var out limitedReviewBuffer
	out.limit = 64 << 10
	if err := c.storeCommand(ctx, store, nil, &out, "for-each-ref", "--format=%(objecttype) %(*objectname) %(taggerdate:unix)", refs.Received()); err == nil {
		fields := strings.Fields(out.String())
		if len(fields) == 3 && fields[0] == "tag" && fields[1] == snapshot {
			if seconds, err := strconv.ParseInt(fields[2], 10, 64); err == nil {
				return time.Unix(seconds, 0).UTC(), nil
			}
		}
	}
	return c.CommitTime(ctx, store, snapshot)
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

// MovedRef keeps the uncommitted changes of an item that moves between
// placements, until its next checkout has them.
func MovedRef(item string) string { return "refs/wi/moved/" + item }

// DeleteStoreRef removes one ref of a slot namespace, or a moved ref.
func (c Client) DeleteStoreRef(ctx context.Context, store, ref string) error {
	if !strings.HasPrefix(ref, "refs/wi/slot/") && !strings.HasPrefix(ref, "refs/wi/moved/") {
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
