package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/regb/workitem/internal/app/contract"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/slotfiles"
	"github.com/regb/workitem/internal/workspacefiles"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// cloneSlot is a slot whose checkout is its own clone, with no remote and no
// copy on the daemon's host. Every operation on its files and its Git runs
// in the slot through the driver's exec: files through the slot file helper,
// Git as commands. Commits cross between the slot and the owned store only as
// bundles: Export fetches the slot's head and a snapshot of its working tree
// into the item's quarantine refs, then moves the item's branch by
// compare-and-swap; Import sends what the slot lacks. The daemon runs Git
// only on the store.
//
// The slot's refs: its branch, checked out; refs/remotes/origin/self, the
// item's branch as the store has it; origin/upstream, the branch it merges
// into; and origin/INTEGRATION, the repository's integration branch.
type cloneSlot struct {
	direct *directSlot
	clone  CloneOptions
}

var _ Slot = (*cloneSlot)(nil)

// CloneOptions are what a clone slot needs from its composition.
type CloneOptions struct {
	// Helper is the argv prefix that runs `wi internal-slot-files` in a slot.
	Helper []string
	// SlotHelper returns that prefix for a relayed slot, which does not see
	// the host's files: wi's build for the slot's platform, put in it.
	SlotHelper func(ctx context.Context, slot Slot, placement *model.Placement) ([]string, error)
	// Upstream resolves the item's upstream to a full ref, or to a commit
	// when the upstream is an item whose branch does not exist yet.
	Upstream func(context.Context, model.Manifest) (string, error)
}

// Clone-mode names inside the slot.
const (
	CloneCheckoutDir = "checkout"
	cloneSelfRef     = "refs/remotes/origin/self"
	cloneUpstreamRef = "refs/remotes/origin/upstream"
)

// IsClone reports a claim whose checkout is a clone slot.
func IsClone(m model.Manifest) bool {
	c := m.Checkout.Claim
	return c != nil && c.Placement != nil && c.Placement.Driver != "host" && c.Placement.CheckoutMode == "clone"
}

func (s *cloneSlot) claim() model.WorkspaceClaim { return s.direct.host.claim }
func (s *cloneSlot) manifest() model.Manifest    { return s.direct.host.manifest }
func (s *cloneSlot) store() string               { return s.manifest().Repository.OperationalRoot() }
func (s *cloneSlot) git() gitpkg.Client          { return gitpkg.New(s.direct.gitExecutable()) }
func (s *cloneSlot) refs() gitpkg.SlotRefs {
	c := s.claim()
	return gitpkg.SlotNamespace(s.manifest().ID, c.Generation)
}
func (s *cloneSlot) branch() string { return ExpectedBranch(s.manifest()) }

// Identity. A clone has no path on the daemon's host.
func (s *cloneSlot) Path() string      { return s.claim().Path }
func (s *cloneSlot) HostPath() string  { return "" }
func (s *cloneSlot) Isolation() string { return s.claim().Placement.Isolation }

func (s *cloneSlot) gitExecutable() string { return s.direct.gitExecutable() }

// Exec runs through the pinned driver in the checkout.
func (s *cloneSlot) Exec(ctx context.Context, req ExecRequest) (int, error) {
	if s.Path() == "" {
		return 0, fmt.Errorf("clone slot is not created yet")
	}
	return s.direct.Exec(ctx, req)
}

// SlotState asks the driver for the slot's state.
func (s *cloneSlot) SlotState(ctx context.Context) (slotprotocol.Status, error) {
	return s.direct.SlotState(ctx)
}

// Ensure checks the driver's slot. The checkout inside is the slot's.
func (s *cloneSlot) Ensure(ctx context.Context) error {
	if s.Path() == "" {
		return fmt.Errorf("clone slot is not created yet")
	}
	return s.direct.ensureDriver(ctx)
}

// run executes argv in dir (relative to the checkout, or the slot root when
// atRoot) and fails on a non-zero status, with bounded standard error.
func (s *cloneSlot) run(ctx context.Context, atRoot bool, argv []string, env []string, stdin io.Reader, stdout io.Writer) error {
	var stderr limitedWriter
	stderr.limit = 16 << 10
	if stdout == nil {
		stdout = io.Discard
	}
	req := ExecRequest{Argv: argv, Environment: env, Explicit: beyondInherited(env), Stdin: stdin, Stdout: stdout, Stderr: &stderr}
	var code int
	var err error
	if atRoot {
		code, err = s.direct.execAt(ctx, s.claim().Placement.Root, req)
	} else {
		code, err = s.Exec(ctx, req)
	}
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if code != 0 {
		return slotStorageError(s.claim().Placement.SlotID, fmt.Errorf("%s in slot exited with status %d: %s", path.Base(argv[0]), code, strings.TrimSpace(stderr.String())))
	}
	return nil
}

func (s *cloneSlot) output(ctx context.Context, limit int, argv ...string) (string, error) {
	out := &limitedWriter{limit: limit}
	if err := s.run(ctx, false, argv, slotGitEnvironment(), nil, out); err != nil {
		return "", err
	}
	if out.exceeded {
		return "", fmt.Errorf("slot output exceeds %d bytes", limit)
	}
	return out.String(), nil
}

// slotGitEnvironment is what Git commands wi runs in a slot receive, as
// checkout Git commands through GitOperations do.
func slotGitEnvironment(extra ...string) []string {
	return append(gitpkg.RepositoryEnvironment(), extra...)
}

// callFiles runs one operation of the slot file helper.
func (s *cloneSlot) callFiles(ctx context.Context, op string, req slotfiles.Request) (slotfiles.Response, error) {
	helper := s.clone.Helper
	relayed := s.claim().Placement.Relayed()
	if relayed {
		// A slot that does not share the host's files runs its own copy
		// of wi, the build of its platform.
		if s.clone.SlotHelper == nil {
			return slotfiles.Response{}, fmt.Errorf("slot file helper is not configured for relayed slots")
		}
		var err error
		if helper, err = s.clone.SlotHelper(ctx, s, s.claim().Placement); err != nil {
			return slotfiles.Response{}, fmt.Errorf("put wi in the slot: %w", err)
		}
	}
	client := slotfiles.Client{Helper: helper, Exec: func(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (int, error) {
		var stderr limitedWriter
		stderr.limit = 16 << 10
		req := ExecRequest{Argv: argv, Stdin: stdin, Stdout: stdout, Stderr: &stderr}
		if !relayed && len(helper) > 0 && filepath.IsAbs(helper[0]) {
			req.Grants = []slotprotocol.Grant{{Path: filepath.Clean(helper[0]), Access: slotprotocol.GrantExecute}}
		}
		return s.Exec(ctx, req)
	}}
	return client.Call(ctx, op, req)
}

// Files, through the slot file helper.
func (s *cloneSlot) List(ctx context.Context) ([]string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	listed, err := GitOperations(s).ListFiles(ctx)
	if err != nil {
		return nil, false, err
	}
	paths, truncated := workspacefiles.Paths(listed)
	return paths, truncated, nil
}
func (s *cloneSlot) Search(ctx context.Context, query string) ([]string, error) {
	return workspacefiles.Search(ctx, func(ctx context.Context, _ string) ([]string, error) { return GitOperations(s).ListFiles(ctx) }, "", query)
}
func (s *cloneSlot) Read(ctx context.Context, p string) (workspacefiles.File, error) {
	if err := workspacefiles.ValidPath(p); err != nil {
		return workspacefiles.File{}, err
	}
	resp, err := s.callFiles(ctx, slotfiles.OpRead, slotfiles.Request{Path: p})
	if err != nil {
		return workspacefiles.File{}, err
	}
	if resp.File == nil || resp.File.Path != p || len(resp.File.Content) > workspacefiles.MaxBytes {
		return workspacefiles.File{}, fmt.Errorf("slot file helper returned an invalid file")
	}
	return *resp.File, nil
}
func (s *cloneSlot) ReadDocument(ctx context.Context, p string) ([]byte, string, error) {
	if err := workspacefiles.ValidPath(p); err != nil {
		return nil, "", err
	}
	resp, err := s.callFiles(ctx, slotfiles.OpDocument, slotfiles.Request{Path: p})
	if err != nil {
		return nil, "", err
	}
	if len(resp.Data) > workspacefiles.MaxDocumentBytes || len(resp.Type) > 256 {
		return nil, "", workspacefiles.ErrDocument
	}
	return resp.Data, resp.Type, nil
}
func (s *cloneSlot) Save(ctx context.Context, p, content, digest string) (workspacefiles.File, error) {
	if err := workspacefiles.ValidPath(p); err != nil {
		return workspacefiles.File{}, err
	}
	if _, err := s.direct.host.current(ctx); err != nil {
		return workspacefiles.File{}, err
	}
	resp, err := s.callFiles(ctx, slotfiles.OpSave, slotfiles.Request{Path: p, Text: content, Digest: digest})
	if err != nil {
		return workspacefiles.File{}, err
	}
	if resp.File == nil || resp.File.Path != p {
		return workspacefiles.File{}, fmt.Errorf("slot file helper returned an invalid file")
	}
	return *resp.File, nil
}
func (s *cloneSlot) Put(ctx context.Context, p string, content []byte, mode fs.FileMode) error {
	if _, err := s.direct.host.current(ctx); err != nil {
		return err
	}
	if len(content) > MaxUploadBytes {
		return fmt.Errorf("upload exceeds %d bytes", MaxUploadBytes)
	}
	_, err := s.callFiles(ctx, slotfiles.OpPut, slotfiles.Request{Path: p, Content: content, Mode: uint32(mode)})
	return err
}
func (s *cloneSlot) AttachedCopyMatches(ctx context.Context, p string, size int64, digest string) (bool, error) {
	if err := workspacefiles.ValidPath(p); err != nil {
		return false, err
	}
	resp, err := s.callFiles(ctx, slotfiles.OpAttachedMatch, slotfiles.Request{Path: p, Size: size, Digest: digest})
	return resp.Match, err
}
func (s *cloneSlot) RemoveAttachedCopy(ctx context.Context, p string) error {
	if err := workspacefiles.ValidPath(p); err != nil {
		return err
	}
	if _, err := s.direct.host.current(ctx); err != nil {
		return err
	}
	_, err := s.callFiles(ctx, slotfiles.OpRemove, slotfiles.Request{Path: p})
	return err
}

// CopyRepositoryFiles uploads the host's repository files with Put.
func (s *cloneSlot) CopyRepositoryFiles(ctx context.Context, source string, skip map[string]bool, log io.Writer) ([]string, error) {
	if _, err := s.direct.host.current(ctx); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(source)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var copied []string
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." || d.IsDir() {
			return err
		}
		if skip[p] {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			if log != nil {
				fmt.Fprintf(log, "skipped %s: not a regular file\n", p)
			}
			return nil
		}
		file, err := root.Open(p)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(file, MaxUploadBytes+1))
		file.Close()
		if err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		if err := s.Put(ctx, p, data, mode); err != nil {
			return fmt.Errorf("copy %s: %w", p, err)
		}
		copied = append(copied, p)
		if log != nil {
			fmt.Fprintf(log, "copied %s\n", p)
		}
		return nil
	})
	return copied, err
}

// Setup marker: in the clone's Git directory, through the helper.
func (s *cloneSlot) SetupClaim(ctx context.Context) (string, error) {
	resp, err := s.callFiles(ctx, slotfiles.OpSetupRead, slotfiles.Request{})
	return resp.Claim, err
}
func (s *cloneSlot) MarkSetup(ctx context.Context) error {
	if _, err := s.direct.host.current(ctx); err != nil {
		return err
	}
	_, err := s.callFiles(ctx, slotfiles.OpSetupWrite, slotfiles.Request{Claim: s.claim().ID})
	return err
}

// Status runs Git in the slot: it is current, unlike the observation.
func (s *cloneSlot) Status(ctx context.Context) (StatusResult, error) {
	m := s.manifest()
	res := StatusResult{WorkItemID: m.ID, State: m.State, Checkout: m.Checkout, Manifest: m, Warnings: []string{}}
	res.Git.ExpectedBranch = ExpectedBranch(m)
	g := GitOperations(s)
	if b, e := g.CurrentBranch(ctx); e == nil {
		res.Git.CurrentBranch = b
		res.Git.BranchMatches = res.Git.ExpectedBranch != "" && b == res.Git.ExpectedBranch
		res.Git.BranchMismatch = res.Git.ExpectedBranch != "" && b != res.Git.ExpectedBranch
	} else {
		res.Git.BranchError = e
		res.Warnings = append(res.Warnings, "could not inspect checkout branch: "+e.Error())
	}
	if h, e := g.Head(ctx); e == nil {
		res.Git.CurrentHead = h
	} else {
		res.Warnings = append(res.Warnings, "could not resolve checkout HEAD: "+e.Error())
	}
	if x, e := g.StatusPorcelain(ctx); e == nil {
		res.Git.StatusPorcelain = x
		res.Git.Dirty = strings.TrimSpace(x) != ""
	} else {
		res.Git.StatusError = e
		res.Warnings = append(res.Warnings, "could not inspect checkout status: "+e.Error())
	}
	return res, nil
}

// Snapshot is the observation: the latest export, read from the store, not
// the slot. It is stale until the next export, never absent once exported.
func (s *cloneSlot) Snapshot(ctx context.Context) (head, branch, status string, err error) {
	latest, err := s.LatestExport(ctx)
	if err != nil {
		return "", "", "", err
	}
	if latest.Head == "" {
		base, err := s.git().StoreRef(ctx, s.store(), s.refs().Base())
		return base, s.branch(), "", err
	}
	var lines []string
	for _, p := range latest.Changes {
		lines = append(lines, " M "+p)
	}
	return latest.Head, s.branch(), strings.Join(lines, "\n"), nil
}

// ObservedAt says the observation is the export of that time.
func (s *cloneSlot) ObservedAt(ctx context.Context) (time.Time, bool) {
	latest, err := s.LatestExport(ctx)
	if err != nil || latest.Snapshot == "" {
		return time.Time{}, false
	}
	return latest.Time, true
}

// LatestExport describes the claim's latest export: its head, snapshot,
// time, and the paths its working tree changed.
func (s *cloneSlot) LatestExport(ctx context.Context) (ExportResult, error) {
	g, store, refs := s.git(), s.store(), s.refs()
	snapshot, err := g.StoreRef(ctx, store, refs.Snapshot())
	if err != nil || snapshot == "" {
		return ExportResult{}, err
	}
	head, err := g.StoreRef(ctx, store, refs.Head())
	if err != nil || head == "" {
		return ExportResult{}, err
	}
	changes, err := g.SnapshotChanges(ctx, store, head, snapshot)
	if err != nil {
		return ExportResult{}, err
	}
	stamp, err := g.SlotExportTime(ctx, store, refs, snapshot)
	if err != nil {
		return ExportResult{}, err
	}
	return ExportResult{Exported: true, Head: head, Snapshot: snapshot, Time: stamp, Changes: changes}, nil
}

// slotHave lists the commits the slot's refs name. The slot may lie; it only
// makes the bundles it receives smaller or unusable for itself.
func (s *cloneSlot) slotHave(ctx context.Context) []string {
	out, err := s.output(ctx, 1<<20, s.gitExecutable(), "for-each-ref", "--format=%(objectname)")
	if err != nil {
		return nil
	}
	var have []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); gitpkg.ValidCommitSHA(line) {
			have = append(have, line)
		}
	}
	return have
}

const importScript = `set -e
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false "$@"; }
if [ "$1" = bundle ]; then
	# Through a file: Git before 2.43 cannot unbundle its standard input.
	f="$(g rev-parse --absolute-git-dir)/wi-import-$$.bundle"
	trap 'rm -f "$f"' EXIT
	cat > "$f"
	g bundle unbundle "$f" >/dev/null
	rm -f "$f"
fi
shift
while [ $# -ge 2 ]; do g update-ref "$1" "$2"; shift 2; done`

// refPair points a slot ref at a store ref, or at a commit.
type refPair struct{ Source, Target string }

// sendRefs gives the slot the store's commits for pairs and points the
// slot's refs at them. It returns each source's commit; absent store refs
// are skipped.
func (s *cloneSlot) sendRefs(ctx context.Context, pairs []refPair) (map[string]string, error) {
	return s.sendRefsHaving(ctx, pairs, nil)
}

// sendRefsHaving is sendRefs with what the slot holds known: the commits
// its refs named before a reset. Nil asks the slot.
func (s *cloneSlot) sendRefsHaving(ctx context.Context, pairs []refPair, have []string) (map[string]string, error) {
	g, store := s.git(), s.store()
	resolved := map[string]string{}
	var sources, args []string
	for _, pair := range pairs {
		sha, seen := resolved[pair.Source]
		if !seen {
			sha = pair.Source
			if !gitpkg.ValidCommitSHA(sha) {
				var err error
				if sha, err = g.StoreRef(ctx, store, pair.Source); err != nil {
					return nil, err
				}
			}
			resolved[pair.Source] = sha
			if sha != "" {
				sources = append(sources, pair.Source)
			}
		}
		if sha != "" {
			args = append(args, pair.Target, sha)
		}
	}
	named, cleanup, err := s.nameCommits(ctx, sources)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	send := func(have []string) error {
		bundle, needed, err := g.PlanSlotBundle(ctx, store, named, have)
		if err != nil {
			return err
		}
		if !needed {
			return s.run(ctx, false, append([]string{"sh", "-c", importScript, "sh", "none"}, args...), slotGitEnvironment(), nil, nil)
		}
		// The bundle streams from the store's Git into the exec's standard
		// input; the daemon holds no more of it than the pipe does.
		reader, writer := io.Pipe()
		written := make(chan error, 1)
		go func() {
			err := g.WriteSlotBundle(ctx, store, bundle, writer)
			writer.CloseWithError(err)
			written <- err
		}()
		runErr := s.run(ctx, false, append([]string{"sh", "-c", importScript, "sh", "bundle"}, args...), slotGitEnvironment(), reader, nil)
		// A slot that stops reading must not leave the writer blocked.
		reader.CloseWithError(errors.New("slot stopped reading the bundle"))
		writeErr := <-written
		if runErr != nil {
			return runErr
		}
		if writeErr != nil {
			return fmt.Errorf("send bundle: %w", writeErr)
		}
		return nil
	}
	if have == nil {
		have = s.slotHave(ctx)
	}
	if err := send(have); err != nil {
		// The slot may lack what it claims; send everything once.
		if err := send(nil); err != nil {
			return nil, fmt.Errorf("import into slot: %w", err)
		}
	}
	return resolved, nil
}

// nameCommits gives bundle sources that are bare commits a temporary ref in
// the item's slot namespace, which a bundle needs. The names send/0..n are
// fixed per claim: two sends into one item at once would overwrite each
// other's. That cannot happen while every caller (seed, import, refresh,
// merge) holds the item's operation lock, as each does today; a caller
// without it must name its refs uniquely.
func (s *cloneSlot) nameCommits(ctx context.Context, sources []string) ([]string, func(), error) {
	names := make([]string, 0, len(sources))
	var updates []gitpkg.RefUpdate
	for i, source := range sources {
		if gitpkg.ValidCommitSHA(source) {
			ref := fmt.Sprintf("%s/send/%d", s.refs().Prefix, i)
			updates = append(updates, gitpkg.RefUpdate{Ref: ref, New: source})
			names = append(names, ref)
			continue
		}
		names = append(names, source)
	}
	if len(updates) == 0 {
		return names, func() {}, nil
	}
	if err := s.git().UpdateStoreRefs(ctx, s.store(), updates); err != nil {
		return nil, nil, err
	}
	return names, func() {
		for _, u := range updates {
			_ = s.git().DeleteStoreRef(context.WithoutCancel(ctx), s.store(), u.Ref)
		}
	}, nil
}

// readOnlyRefs are the store branches the slot sees: its own as
// origin/self, the integration branch, and its upstream as origin/upstream.
func (s *cloneSlot) readOnlyRefs(ctx context.Context) ([]refPair, error) {
	m := s.manifest()
	pairs := []refPair{{"refs/heads/" + s.branch(), cloneSelfRef}}
	if integration := strings.TrimSpace(m.Repository.IntegrationBranch); integration != "" {
		pairs = append(pairs, refPair{"refs/heads/" + integration, "refs/remotes/origin/" + integration})
	}
	if s.clone.Upstream != nil {
		upstream, err := s.clone.Upstream(ctx, m)
		if err != nil {
			return nil, err
		}
		if upstream != "" {
			pairs = append(pairs, refPair{upstream, cloneUpstreamRef})
		}
	}
	return pairs, nil
}

// storeExclude is the store's info/exclude, which lists repository files
// and setup staging directories. It is host-owned, bounded input.
func (s *cloneSlot) storeExclude() []byte {
	file, err := os.Open(filepath.Join(s.store(), "info", "exclude"))
	if err != nil {
		return nil
	}
	defer file.Close()
	data, _ := io.ReadAll(io.LimitReader(file, 1<<20))
	return data
}

// resetCloneScript gives a warm slot's clone a fresh Git directory that
// keeps only the previous one's objects: no refs, configuration, hooks,
// index or state of the item before. Git runs only on the fresh directory.
// A Git directory that is not a plain directory is replaced whole.
const resetCloneScript = `set -e
dir=$1 branch=$2
cd "$dir"
rm -rf ../objects.wi-keep
if [ -d .git ] && [ ! -L .git ] && [ -d .git/objects ] && [ ! -L .git/objects ]; then
	mv .git/objects ../objects.wi-keep
fi
rm -rf .git
git init -q --template= .
if [ -d ../objects.wi-keep ]; then
	rm -rf .git/objects
	mv ../objects.wi-keep .git/objects
	rm -f .git/objects/info/alternates .git/objects/info/http-alternates
fi
git symbolic-ref HEAD "refs/heads/$branch"`

// cleanCloneScript makes the checkout the branch's tree and removes what
// Git does not track but the keep paths, which follow the branch and head.
const cleanCloneScript = `set -e
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false "$@"; }
branch=$1 head=$2; shift 2
g update-ref "refs/heads/$branch" "$head"
g symbolic-ref HEAD "refs/heads/$branch"
g reset -q --hard
g "$@"`

// Seed creates the slot's clone at claim, or completes an interrupted seed.
// A retried seed receives only what it lacks. A warm slot's clone (its
// placement reused) is reset first: it keeps only its objects, which make
// the bundle small, and its checkout is cleaned but the keep paths. Seed
// then returns what the cleaning removed.
func (s *cloneSlot) Seed(ctx context.Context, keep []string) ([]string, error) {
	if _, err := s.direct.host.current(ctx); err != nil {
		return nil, err
	}
	branch := s.branch()
	if branch == "" {
		return nil, fmt.Errorf("clone seed requires the item's branch")
	}
	reused := s.claim().Placement.Reused
	var have []string
	if reused {
		// The objects the slot claims to hold, read before its refs go.
		// Its own Git runs with no configuration of the slot's: a global
		// one in the slot's home is ignored too.
		have = s.slotHave(ctx)
		env := slotGitEnvironment("GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if err := s.run(ctx, true, []string{"sh", "-c", `[ -d "$1" ] && [ ! -L "$1" ] || { rm -rf "$1"; mkdir "$1"; }`, "sh", CloneCheckoutDir}, env, nil, nil); err != nil {
			return nil, fmt.Errorf("reset clone: %w", err)
		}
		if err := s.run(ctx, true, []string{"sh", "-c", resetCloneScript, "sh", CloneCheckoutDir, branch}, env, nil, nil); err != nil {
			return nil, fmt.Errorf("reset clone: %w", err)
		}
	}
	const seedScript = `set -e
dir=$1 branch=$2
[ ! -e "$dir/.git" ] || exit 0
rm -rf "$dir.partial"
git init -q --template= "$dir.partial"
git -C "$dir.partial" symbolic-ref HEAD "refs/heads/$branch"
mv "$dir.partial" "$dir"`
	if err := s.run(ctx, true, []string{"sh", "-c", seedScript, "sh", CloneCheckoutDir, branch}, slotGitEnvironment(), nil, nil); err != nil {
		return nil, fmt.Errorf("create clone: %w", err)
	}
	refs, err := s.readOnlyRefs(ctx)
	if err != nil {
		return nil, err
	}
	resolved, err := s.sendRefsHaving(ctx, refs, have)
	if err != nil {
		return nil, err
	}
	head := resolved["refs/heads/"+branch]
	if head == "" {
		return nil, fmt.Errorf("item branch %s is not in the store", branch)
	}
	var removed []string
	if reused {
		out := &limitedWriter{limit: 4 << 20}
		argv := append([]string{"sh", "-c", cleanCloneScript, "sh", branch, head}, gitpkg.CleanArgs(keep)...)
		env := slotGitEnvironment("GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if err := s.run(ctx, false, argv, env, nil, out); err != nil {
			return nil, fmt.Errorf("clean clone: %w", err)
		}
		removed = gitpkg.ParseCleanOutput(out.String())
	}
	// A fresh clone gets its branch and files; a seeded one keeps its own.
	const checkoutScript = `set -e
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false "$@"; }
branch=$1 head=$2
if g rev-parse -q --verify "refs/heads/$branch" >/dev/null; then exit 0; fi
g update-ref "refs/heads/$branch" "$head" ""
g symbolic-ref HEAD "refs/heads/$branch"
g reset -q --hard`
	if err := s.run(ctx, false, []string{"sh", "-c", checkoutScript, "sh", branch, head}, slotGitEnvironment(), nil, nil); err != nil {
		return nil, fmt.Errorf("check out clone: %w", err)
	}
	const excludeScript = `set -e
d=$(git rev-parse --git-dir)
mkdir -p "$d/info"
cat > "$d/info/exclude"`
	if err := s.run(ctx, false, []string{"sh", "-c", excludeScript}, slotGitEnvironment(), bytes.NewReader(s.storeExclude()), nil); err != nil {
		return nil, fmt.Errorf("write clone excludes: %w", err)
	}
	base, err := s.git().StoreRef(ctx, s.store(), s.refs().Base())
	if err != nil {
		return nil, err
	}
	if base == "" {
		return removed, s.git().UpdateStoreRefs(ctx, s.store(), []gitpkg.RefUpdate{{Ref: s.refs().Base(), New: head, Old: gitpkg.RefAbsent}})
	}
	return removed, nil
}

// ExportResult says what an export did. Moved: the item's branch moved to
// Head. Behind: the store's branch has commits the slot lacks, so the branch
// did not move (the export fence); the slot's commits are kept in the
// quarantine refs, and its agent must rebase onto origin/self.
type ExportResult struct {
	Exported  bool
	Head      string
	Snapshot  string
	Tree      string
	Time      time.Time
	Changes   []string
	Moved     bool
	Behind    bool
	StoreHead string
	Excluded  []string
}

// ImportResult says what an import did. Advanced: the slot's branch moved to
// the store's head in place. Behind: it could not, and is left for its agent
// to rebase onto origin/self.
type ImportResult struct {
	Imported  bool
	Advanced  bool
	Behind    bool
	StoreHead string
}

// The snapshot's index is wi's own and stays in the slot between exports: it
// remembers which files it read, so that an export reads only what changed
// since, not the whole tree. An export takes it by renaming it, which keeps
// its time (Git compares it with the files') and leaves none to another; one
// that fails, or finds it unusable, starts from none.
const exportScript = `set -e
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.splitIndex=false -c index.sparse=false "$@"; }
branch=$1; shift
current=$(g symbolic-ref -q HEAD || true)
if [ "$current" != "refs/heads/$branch" ]; then echo "the slot's checkout is on ${current:-a detached HEAD}, not $branch" >&2; exit 3; fi
negatives=
while [ $# -gt 0 ] && [ "$1" != -- ]; do
	if g cat-file -e "$1^{commit}" 2>/dev/null; then negatives="$negatives ^$1"; fi
	shift
done
[ $# -gt 0 ] && shift
gitdir=$(g rev-parse --absolute-git-dir)
index="$gitdir/wi-export-index-$$"
trap 'rm -f "$index"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
kept="$gitdir/wi-export-index"
rm -f "$index"
if [ -f "$kept" ] && [ ! -L "$kept" ]; then mv -f "$kept" "$index"; fi
head=$(g rev-parse --verify "HEAD^{commit}")
cat > "$gitdir/wi-exclude"
export GIT_INDEX_FILE="$index"
g read-tree --reset "$head" 2>/dev/null || { rm -f "$index"; g read-tree "$head"; }
g -c core.excludesFile="$gitdir/wi-exclude" add -A -- . "$@"
tree=$(g write-tree)
unset GIT_INDEX_FILE
mv -f "$index" "$kept"
snapshot=$(echo "wi export snapshot" | g -c commit.gpgsign=false commit-tree "$tree" -p "$head")
g update-ref refs/wi/export/snapshot "$snapshot"
g bundle create -q - refs/wi/export/snapshot $negatives`

// Export makes the slot's commits and a snapshot of its working tree, minus
// excluded untracked paths, available in the store, then moves the item's
// branch by compare-and-swap from the store head the slot is known to
// contain. It never moves another ref of the store.
func (s *cloneSlot) Export(ctx context.Context, excluded ...string) (ExportResult, error) {
	if _, err := s.direct.host.current(ctx); err != nil {
		return ExportResult{}, err
	}
	g, store, refs, branch := s.git(), s.store(), s.refs(), s.branch()
	base, err := g.StoreRef(ctx, store, refs.Base())
	if err != nil {
		return ExportResult{}, err
	}
	storeHead, err := g.StoreRef(ctx, store, "refs/heads/"+branch)
	if err != nil {
		return ExportResult{}, err
	}
	argv := []string{"sh", "-c", exportScript, "sh", branch}
	known := map[string]bool{}
	for _, sha := range []string{base, storeHead} {
		if sha != "" && !known[sha] {
			known[sha] = true
			argv = append(argv, sha)
		}
	}
	argv = append(argv, "--")
	var reported []string
	for _, p := range excluded {
		if err := workspacefiles.ValidPath(p); err != nil {
			return ExportResult{}, err
		}
		argv = append(argv, ":(exclude,literal)"+p)
		reported = append(reported, p)
	}
	file, err := os.CreateTemp("", "wi-export-*.bundle")
	if err != nil {
		return ExportResult{}, err
	}
	defer os.Remove(file.Name())
	out := &limitedFile{file: file, limit: gitpkg.MaxExportBundle}
	date := time.Now().UTC().Format(time.RFC3339)
	env := slotGitEnvironment("GIT_AUTHOR_NAME=Wi checkpoint", "GIT_AUTHOR_EMAIL=wi@localhost", "GIT_COMMITTER_NAME=Wi checkpoint", "GIT_COMMITTER_EMAIL=wi@localhost", "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	// The store's ignore rules (repository files, setup staging) apply to
	// the snapshot whatever the clone's own configuration says.
	runErr := s.run(ctx, false, argv, env, bytes.NewReader(s.storeExclude()), out)
	closeErr := file.Close()
	if out.exceeded {
		return ExportResult{}, fmt.Errorf("export from slot exceeds %d bytes", gitpkg.MaxExportBundle)
	}
	if err := errors.Join(runErr, closeErr); err != nil {
		return ExportResult{}, fmt.Errorf("export from slot: %w", err)
	}
	fetched, err := g.FetchSlotExport(ctx, store, file.Name(), refs)
	if err != nil {
		return ExportResult{}, err
	}
	tree, err := g.ReviewTree(ctx, store, fetched.Snapshot)
	if err != nil {
		return ExportResult{}, err
	}
	changes, err := g.SnapshotChanges(ctx, store, fetched.Head, fetched.Snapshot)
	if err != nil {
		return ExportResult{}, err
	}
	result := ExportResult{Exported: true, Head: fetched.Head, Snapshot: fetched.Snapshot, Tree: tree, Time: fetched.Time, Changes: changes, StoreHead: storeHead, Excluded: reported}
	switch {
	case storeHead == fetched.Head:
		if base != storeHead {
			err = g.UpdateStoreRefs(ctx, store, []gitpkg.RefUpdate{{Ref: refs.Base(), New: storeHead, Old: expected(base)}})
		}
	case storeHead != "" && storeHead == base:
		err = g.UpdateStoreRefs(ctx, store, []gitpkg.RefUpdate{{Ref: "refs/heads/" + branch, New: fetched.Head, Old: storeHead}, {Ref: refs.Base(), New: fetched.Head, Old: expected(base)}})
		result.Moved = err == nil
	default:
		// The store advanced since the slot last saw it. The slot's head
		// moves the branch only once it descends from the store's.
		contains := false
		if storeHead != "" {
			contains, err = g.IsAncestor(ctx, store, storeHead, fetched.Head)
			if err != nil {
				return result, err
			}
		}
		if contains {
			err = g.UpdateStoreRefs(ctx, store, []gitpkg.RefUpdate{{Ref: "refs/heads/" + branch, New: fetched.Head, Old: storeHead}, {Ref: refs.Base(), New: fetched.Head, Old: expected(base)}})
			result.Moved = err == nil
		} else {
			result.Behind = true
		}
	}
	if err != nil {
		// Another export of the same commit, such as the one at the end of
		// a turn, may have been first: the branch is where it belongs.
		head, headErr := g.StoreRef(ctx, store, "refs/heads/"+branch)
		known, baseErr := g.StoreRef(ctx, store, refs.Base())
		if headErr != nil || baseErr != nil || head != fetched.Head || known != fetched.Head {
			return result, fmt.Errorf("move item branch: %w", err)
		}
		result.Moved = storeHead != fetched.Head
	}
	if result.Moved {
		result.StoreHead = fetched.Head
	}
	return result, nil
}

// Import refreshes the slot's read-only refs from the store and, when wi
// moved the item's branch in the store, advances the slot's branch in place
// if the slot still holds the head it last exported and its uncommitted
// files do not overlap the incoming ones. Otherwise the slot is left behind:
// origin/self has the store's head for its agent to rebase onto.
func (s *cloneSlot) Import(ctx context.Context) (ImportResult, error) {
	if _, err := s.direct.host.current(ctx); err != nil {
		return ImportResult{}, err
	}
	refs, err := s.readOnlyRefs(ctx)
	if err != nil {
		return ImportResult{}, err
	}
	resolved, err := s.sendRefs(ctx, refs)
	if err != nil {
		return ImportResult{}, err
	}
	g, store, slotRefs, branch := s.git(), s.store(), s.refs(), s.branch()
	storeHead := resolved["refs/heads/"+branch]
	result := ImportResult{Imported: true, StoreHead: storeHead}
	base, err := g.StoreRef(ctx, store, slotRefs.Base())
	if err != nil || storeHead == "" || storeHead == base {
		return result, err
	}
	// The slot's head and branch are its word. They decide only whether
	// the slot is advanced or left behind, never what a store ref holds:
	// base moves only to storeHead, a value the store resolved itself. A
	// slot that lies can only fence itself or skip its own advance.
	head, err := GitOperations(s).Head(ctx)
	if err != nil {
		return result, err
	}
	current, err := GitOperations(s).CurrentBranch(ctx)
	if err != nil {
		return result, err
	}
	if current == branch && head == storeHead {
		return result, g.UpdateStoreRefs(ctx, store, []gitpkg.RefUpdate{{Ref: slotRefs.Base(), New: storeHead}})
	}
	if current != branch || head != base {
		result.Behind = true
		return result, nil
	}
	const advanceScript = `set -e
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false "$@"; }
branch=$1 old=$2 new=$3
g update-ref "refs/heads/$branch" "$new" "$old"
if ! g read-tree -m -u "$old" "$new"; then
	g update-ref "refs/heads/$branch" "$old" "$new"
	exit 4
fi`
	if err := s.run(ctx, false, []string{"sh", "-c", advanceScript, "sh", branch, base, storeHead}, slotGitEnvironment(), nil, nil); err != nil {
		result.Behind = true
		return result, nil
	}
	result.Advanced = true
	return result, g.UpdateStoreRefs(ctx, store, []gitpkg.RefUpdate{{Ref: slotRefs.Base(), New: storeHead, Old: base}})
}

// CaptureReviewSnapshot is an export: its snapshot is the revision.
func (s *cloneSlot) CaptureReviewSnapshot(ctx context.Context, excluded ...string) (contract.CheckoutSnapshot, error) {
	exported, err := s.Export(ctx, excluded...)
	if err != nil {
		return contract.CheckoutSnapshot{}, err
	}
	result := contract.CheckoutSnapshot{Commit: exported.Snapshot, Tree: exported.Tree, Head: exported.Head, Branch: s.branch()}
	for _, p := range exported.Excluded {
		result.Excluded = append(result.Excluded, contract.SnapshotExclusion{Path: p, Reason: "item attachment"})
	}
	return result, nil
}

// expected is a ref's value for compare-and-swap: absent when empty.
func expected(sha string) string {
	if sha == "" {
		return gitpkg.RefAbsent
	}
	return sha
}

type limitedWriter struct {
	bytes.Buffer
	limit    int
	exceeded bool
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.Len()+len(p) > w.limit {
		w.exceeded = true
		room := w.limit - w.Len()
		if room > 0 {
			w.Buffer.Write(p[:room])
		}
		return len(p), nil
	}
	return w.Buffer.Write(p)
}

type limitedFile struct {
	file     *os.File
	limit    int64
	written  int64
	exceeded bool
}

func (w *limitedFile) Write(p []byte) (int, error) {
	if w.written+int64(len(p)) > w.limit {
		w.exceeded = true
		return 0, fmt.Errorf("output limit exceeded")
	}
	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

// CommitExporter is a slot whose commits reach the store only through it:
// a clone slot.
type CommitExporter interface {
	// ExportCommit copies commit, which the slot's checkout has, into the
	// store, where its pin ref keeps it.
	ExportCommit(ctx context.Context, commit string) error
}

var _ CommitExporter = (*cloneSlot)(nil)

const exportCommitScript = `set -e
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false "$@"; }
commit=$1; shift
if ! g cat-file -e "$commit^{commit}" 2>/dev/null; then echo "commit $commit is not in the slot's checkout" >&2; exit 3; fi
negatives=
for have in "$@"; do
	if g cat-file -e "$have^{commit}" 2>/dev/null; then negatives="$negatives ^$have"; fi
done
g update-ref refs/wi/export/commit "$commit"
g bundle create -q - refs/wi/export/commit $negatives
g update-ref -d refs/wi/export/commit`

// ExportCommit sends the store a bundle of commit from the slot's checkout,
// leaving out what the store already has of what the slot's refs name, and
// keeps it under its pin ref. It moves no other ref of the store.
func (s *cloneSlot) ExportCommit(ctx context.Context, commit string) error {
	if !gitpkg.ValidCommitSHA(commit) {
		return fmt.Errorf("a full commit ID is required, not %q", commit)
	}
	if _, err := s.direct.host.current(ctx); err != nil {
		return err
	}
	g, store := s.git(), s.store()
	known, err := g.StoreHasCommits(ctx, store, s.slotHave(ctx))
	if err != nil {
		return err
	}
	argv := []string{"sh", "-c", exportCommitScript, "sh", commit}
	for sha := range known {
		argv = append(argv, sha)
	}
	file, err := os.CreateTemp("", "wi-commit-*.bundle")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	out := &limitedFile{file: file, limit: gitpkg.MaxExportBundle}
	runErr := s.run(ctx, false, argv, slotGitEnvironment(), nil, out)
	closeErr := file.Close()
	if out.exceeded {
		return fmt.Errorf("commit bundle from slot exceeds %d bytes", gitpkg.MaxExportBundle)
	}
	if err := errors.Join(runErr, closeErr); err != nil {
		return fmt.Errorf("export commit from slot: %w", err)
	}
	return g.FetchSlotCommit(ctx, store, file.Name(), s.refs(), commit)
}
