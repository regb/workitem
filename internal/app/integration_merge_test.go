package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/regb/workitem/internal/app"
	reviewcore "github.com/regb/workitem/internal/app/core/review"
	"github.com/regb/workitem/internal/coordinator"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/lock"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/store"
	"github.com/regb/workitem/internal/testutil"
)

type mergeRecords struct {
	mu        sync.Mutex
	state     reviewcore.State
	failMerge bool
}

func (r *mergeRecords) LoadReview(context.Context, string) (reviewcore.State, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, _ := json.Marshal(r.state)
	var state reviewcore.State
	_ = json.Unmarshal(b, &state)
	return state, nil
}
func (r *mergeRecords) StoreReview(_ context.Context, s reviewcore.State, expected uint64, operation, kind string, ids map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if kind == "merged" && r.failMerge {
		return errors.New("merge record failed")
	}
	if r.state.Version != expected {
		return errors.New("stale")
	}
	s.Version = expected + 1
	b, _ := json.Marshal(s)
	r.state = reviewcore.State{}
	return json.Unmarshal(b, &r.state)
}
func TestMergeSquashesDirtyAndCommittedWorkAndAdvancesContinuation(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "feature.txt", "first\n")
	runMergeGit(t, source, "add", ".")
	runMergeGit(t, source, "commit", "-m", "first")
	beforeInput := mergeGitOutput(t, source, "rev-parse", "HEAD")
	writeMergeFile(t, source, "feature.txt", "second uncommitted\n")
	writeMergeFile(t, repo, "main.txt", "upstream\n")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "target advanced")
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
	if err != nil {
		t.Fatal(err)
	}
	if !result.SourceCommitted || !result.Rebased || !result.SourceAdvanced || !result.Recorded {
		t.Fatal(result)
	}
	after := mergeGitOutput(t, repo, "rev-parse", "main")
	if mergeGitOutput(t, repo, "rev-parse", after+"^") != before || mergeGitOutput(t, source, "rev-parse", "HEAD") != after {
		t.Fatal("wrong squash parent or continuation")
	}
	if mergeGitOutput(t, repo, "show", "main:feature.txt") != "second uncommitted" {
		t.Fatal("dirty work not integrated")
	}
	if mergeGitOutput(t, repo, "log", "-1", "--format=%s", after) != "Merge Feature" {
		t.Fatal("squash did not default to title")
	}
	if mergeGitOutput(t, source, "status", "--porcelain") != "" {
		t.Fatal("continued checkout dirty")
	}
	records, _ := a.ReviewRecords.LoadReview(context.Background(), item)
	input := records.Revisions[0]
	if input.Head != beforeInput || input.Trigger != "merge" || records.Base != after || records.Merges[0].Revision != input.ID || records.Merges[0].Tree != result.Tree {
		t.Fatal("merge evidence did not separate input and result", records)
	}
	cmd := exec.Command("git", "-C", repo, "merge-base", "--is-ancestor", input.Commit, after)
	if err := cmd.Run(); err == nil {
		t.Fatal("private snapshot ancestry exported")
	}
	writeMergeFile(t, source, "later.txt", "next work\n")
	second, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, Message: "Next squash"})
	if err != nil {
		t.Fatal(err)
	}
	records, _ = a.ReviewRecords.LoadReview(context.Background(), item)
	if records.Revisions[1].Base != after || records.Revisions[0].Base == after || records.Base != second.Commit {
		t.Fatal("merge boundary did not establish next base")
	}
}
func TestMergeRebasePreservesSeries(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	base := mergeGitOutput(t, repo, "rev-parse", "main")
	for _, name := range []string{"one", "two"} {
		writeMergeFile(t, source, name, name)
		runMergeGit(t, source, "add", ".")
		runMergeGit(t, source, "commit", "-m", name)
	}
	tip := mergeGitOutput(t, source, "rev-parse", "HEAD")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, Rebase: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Commit != tip || mergeGitOutput(t, repo, "rev-list", "--count", base+"..main") != "2" {
		t.Fatal("series flattened or replaced", result)
	}
}

// A turn's end captures work before it is committed, and a merge of the same
// files reuses that revision. It still keeps the commits made since, and only
// what they leave out becomes a commit of its own.
func TestMergeRebaseKeepsCommitsMadeAfterCapture(t *testing.T) {
	for _, tc := range []struct {
		name            string
		commit          []string
		advance         bool
		want            string
		sourceCommitted bool
	}{
		{name: "all", commit: []string{"one", "two"}, want: "two\none"},
		{name: "all onto a newer target", commit: []string{"one", "two"}, advance: true, want: "two\none\nupstream"},
		{name: "some", commit: []string{"one"}, want: "wi: uncommitted changes at merge\none", sourceCommitted: true},
		{name: "some onto a newer target", commit: []string{"one"}, advance: true, want: "wi: uncommitted changes at merge\none\nupstream", sourceCommitted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, repo, source, item := setupMergeWorkItem(t)
			base := mergeGitOutput(t, repo, "rev-parse", "main")
			writeMergeFile(t, source, "one", "one\n")
			writeMergeFile(t, source, "two", "two\n")
			m, err := a.ResolveItem(t.Context(), app.ResolveOptions{Selector: item})
			if err != nil {
				t.Fatal(err)
			}
			captured, err := a.CaptureCheckpoint(t.Context(), app.CheckpointOptions{ResolveOptions: app.ResolveOptions{Selector: item}, CaptureID: "turn-end", ClaimID: m.Checkout.Claim.ID, ClaimGeneration: m.Checkout.Claim.Generation, Trigger: "settled"})
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.commit {
				runMergeGit(t, source, "add", name)
				runMergeGit(t, source, "commit", "-m", name)
			}
			if tc.advance {
				writeMergeFile(t, repo, "main.txt", "upstream\n")
				runMergeGit(t, repo, "add", ".")
				runMergeGit(t, repo, "commit", "-m", "upstream")
			}
			result, err := a.MergeWorkItem(t.Context(), app.MergeOptions{Selector: item, Rebase: true})
			if err != nil {
				t.Fatal(err)
			}
			if got := mergeGitOutput(t, repo, "log", "--format=%s", base+"..main"); got != tc.want {
				t.Fatalf("merged:\n%s\nwant:\n%s", got, tc.want)
			}
			if result.SourceCommitted != tc.sourceCommitted || result.NotWhatWasReviewed {
				t.Fatalf("result: %+v", result)
			}
			for _, name := range []string{"one", "two"} {
				if mergeGitOutput(t, repo, "show", "main:"+name) != name {
					t.Fatalf("%s is not merged", name)
				}
			}
			records, _ := a.ReviewRecords.LoadReview(t.Context(), item)
			if records.Merges[0].Revision != captured.Revision.ID {
				t.Fatalf("merged %s, not the captured %s", records.Merges[0].Revision, captured.Revision.ID)
			}
		})
	}
}

func TestMergeAlreadyContainedDoesNotCreateEmptyCommit(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, repo, "new.txt", "target work")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "advance")
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
	if err != nil {
		t.Fatal(err)
	}
	if result.TargetAdvanced || result.Commit != before || mergeGitOutput(t, source, "rev-parse", "HEAD") != before {
		t.Fatal("contained merge made an empty commit", result)
	}
}
func TestMergeConflictLeavesCheckoutsAndRefsUntouched(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "README.md", "source conflict\n")
	writeMergeFile(t, repo, "README.md", "target conflict\n")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "target conflict commit")
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	head := mergeGitOutput(t, source, "rev-parse", "HEAD")
	status := mergeGitOutput(t, source, "status", "--porcelain")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
	var conflict *gitpkg.MergeConflictError
	if !errors.As(err, &conflict) || !strings.Contains(err.Error(), "README.md") || !strings.Contains(err.Error(), "target conflict commit") || result.SourceCommitted || result.TargetAdvanced {
		t.Fatal(result, err)
	}
	if mergeGitOutput(t, repo, "rev-parse", "main") != before || mergeGitOutput(t, source, "rev-parse", "HEAD") != head || mergeGitOutput(t, source, "status", "--porcelain") != status {
		t.Fatal("conflict changed refs or index")
	}
	if readMergeFile(t, source, "README.md") != "source conflict\n" {
		t.Fatal("conflict touched source")
	}
}

type mergeCASFault struct {
	gitpkg.Client
	ref    string
	failed bool
}

func (g *mergeCASFault) PublishMergeRefs(ctx context.Context, dir, sourceRef, sourceOld, targetRef, targetOld, result string) error {
	if !g.failed && (g.ref == sourceRef || g.ref == targetRef) {
		g.failed = true
		return errors.New("simulated ref movement")
	}
	return g.Client.PublishMergeRefs(ctx, dir, sourceRef, sourceOld, targetRef, targetOld, result)
}
func TestMergeTargetAndSourceCASFailuresAreAtomic(t *testing.T) {
	for _, sourceFailure := range []bool{false, true} {
		t.Run(fmt.Sprint(sourceFailure), func(t *testing.T) {
			a, repo, source, item := setupMergeWorkItem(t)
			writeMergeFile(t, source, "work.txt", "work")
			branch := mergeGitOutput(t, source, "branch", "--show-current")
			ref := "refs/heads/main"
			if sourceFailure {
				ref = "refs/heads/" + branch
			}
			a.Git = &mergeCASFault{Client: gitpkg.New("git"), ref: ref}
			before := mergeGitOutput(t, repo, "rev-parse", "main")
			result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
			records, _ := a.ReviewRecords.LoadReview(context.Background(), item)
			if err == nil || result.TargetAdvanced || len(records.Merges) != 0 || mergeGitOutput(t, repo, "rev-parse", "main") != before {
				t.Fatal(result, err)
			}
			if mergeGitOutput(t, source, "show", "HEAD:work.txt") != "work" {
				t.Fatal("pending source work lost")
			}
		})
	}
}
func TestMergeRecordFailureDoesNotRollBackPublishedTarget(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "work.txt", "work")
	a.ReviewRecords.(*mergeRecords).failMerge = true
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
	if err == nil || !result.TargetAdvanced || result.Recorded || mergeGitOutput(t, repo, "rev-parse", "main") == before {
		t.Fatal("lost durable target step", result, err)
	}
}
func TestMergeKeepsItemBranchSemantics(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	runMergeGit(t, source, "checkout", "-b", "other")
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	if _, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item}); err == nil {
		t.Fatal("switched checkout was merged")
	}
	if mergeGitOutput(t, repo, "rev-parse", "main") != before {
		t.Fatal("target moved")
	}
}

// mergeFixtureStore hydrates registered repository references just as the
// daemon store does, while keeping fixture writes in the native test store.
type mergeFixtureStore struct {
	*store.Store
	repository model.Repository
}

func (s *mergeFixtureStore) hydrate(m model.Manifest, err error) (model.Manifest, error) {
	if err == nil && m.Repository.ID == s.repository.ID {
		repo := s.repository
		repo.CreatedFromCommit = m.Repository.CreatedFromCommit
		m.Repository = repo
	}
	return m, err
}
func (s *mergeFixtureStore) LoadManifest(id string) (model.Manifest, error) {
	return s.hydrate(s.Store.LoadManifest(id))
}
func (s *mergeFixtureStore) Resolve(id string) (model.Manifest, error) {
	return s.hydrate(s.Store.Resolve(id))
}
func (s *mergeFixtureStore) FindByWorktree(path string) (model.Manifest, error) {
	return s.hydrate(s.Store.FindByWorktree(path))
}

func createMergeFixtureItem(t *testing.T, a *app.App, branch, slot string) model.Manifest {
	t.Helper()
	st := a.Store.(*mergeFixtureStore)
	id, err := model.NewID()
	if err != nil {
		t.Fatal(err)
	}
	head := mergeGitOutput(t, st.repository.OperationalRoot(), "rev-parse", "main")
	m := model.NewManifest(id, branch, branch, nil, false, testutil.Time(), model.Repository{ID: st.repository.ID, CreatedFromCommit: head}, model.NewCheckout(model.WorkspaceKindManagedSlot, model.ExecutorLocal, branch))
	m.State = model.StateActive
	if branch == "feature" {
		m.Title = "Merge Feature"
	}
	m.Upstream = &model.ItemUpstream{Branch: "main"}
	parent := filepath.Join(st.WorktreesDir(), st.repository.ID)
	if err := os.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, slot)
	if _, err := m.Checkout.AssignNewClaim(model.ExecutorLocal, st.repository.ID, slot, path); err != nil {
		t.Fatal(err)
	}
	args := []string{"worktree", "add"}
	if branch != "main" {
		args = append(args, "-b", branch)
	}
	args = append(args, path, "main")
	runMergeGit(t, st.repository.OperationalRoot(), args...)
	if err := st.CreateItem(t.Context(), m, model.NewEvent(testutil.Time(), "work_item.created", "wi", nil)); err != nil {
		t.Fatal(err)
	}
	m.Repository = st.repository
	m.Repository.CreatedFromCommit = head
	return m
}

func setupMergeWorkItem(t *testing.T) (*app.App, string, string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	seed := t.TempDir()
	runMergeGit(t, seed, "init", "-b", "main")
	runMergeGit(t, seed, "config", "user.email", "test@example.com")
	runMergeGit(t, seed, "config", "user.name", "Test User")
	writeMergeFile(t, seed, "README.md", "initial\n")
	runMergeGit(t, seed, "add", "README.md")
	runMergeGit(t, seed, "commit", "-m", "initial")
	st := store.New(t.TempDir())
	repoID, _ := model.NewID()
	bare, _ := model.OwnedRepositoryGitDir(st.Root, repoID)
	g := gitpkg.New("git")
	if err := g.ImportBare(t.Context(), model.BareImportOptions{Source: seed, Destination: bare, IntegrationBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	runMergeGit(t, bare, "config", "user.email", "test@example.com")
	runMergeGit(t, bare, "config", "user.name", "Test User")
	runMergeGit(t, bare, "branch", "integration", "main")
	db, err := coordinator.OpenDatabase(st.Root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.RegisterRepository(coordinator.RegisterRepositoryCommand{ID: repoID, ProtocolVersion: coordinator.ProtocolVersion, Repository: model.OwnedRepository{ID: repoID, Name: "merge-test", IntegrationBranch: "integration", CreatedAt: testutil.Time()}, CreatedAt: testutil.Time()})
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	application := newTestApp(st, g)
	application.Store = &mergeFixtureStore{Store: st, repository: model.Repository{ID: repoID, Name: "merge-test", IntegrationBranch: "integration", CurrentRoot: bare}}
	application.Tmux = &fakeTmux{}
	application.Clock = fixedClock{testutil.Time()}
	target := createMergeFixtureItem(t, application, "main", "slot-0001")
	source := createMergeFixtureItem(t, application, "feature", "slot-0002")
	application.ReviewRecords = &mergeRecords{state: reviewcore.New(source.ID, repoID)}
	return application, target.Checkout.Claim.Path, source.Checkout.Claim.Path, source.ID
}
func writeMergeFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readMergeFile(t *testing.T, root, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func runMergeGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func mergeGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

type mergeNoRebase struct {
	gitpkg.Client
	called bool
}

func (g *mergeNoRebase) RebaseOnto(context.Context, string, string) error {
	g.called = true
	return errors.New("unexpected rebase")
}

type mergeAncestryFailure struct{ gitpkg.Client }

func (mergeAncestryFailure) StoreMerge(context.Context, string, string, string, string, string, bool, string) (gitpkg.StoreMergeResult, error) {
	return gitpkg.StoreMergeResult{}, errors.New("injected trial merge failure")
}
func TestMergeFailsClosedWhenTrialFails(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	a.Git = mergeAncestryFailure{gitpkg.New("git")}
	head := mergeGitOutput(t, source, "rev-parse", "HEAD")
	target := mergeGitOutput(t, repo, "rev-parse", "main")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, Rebase: true})
	if err == nil || !strings.Contains(err.Error(), "trial merge failure") || result.TargetAdvanced {
		t.Fatal(result, err)
	}
	if mergeGitOutput(t, source, "rev-parse", "HEAD") != head || mergeGitOutput(t, repo, "rev-parse", "main") != target {
		t.Fatal("trial failure changed refs")
	}
}
func TestMergeMissingRegisteredTargetRefusesBeforeRebase(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	_ = repo
	targetItem := createMergeFixtureItem(t, a, "develop", "slot-0003")
	target := targetItem.Checkout.Claim.Path
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	writeMergeFile(t, source, "feature.txt", "feature")
	runMergeGit(t, source, "add", ".")
	runMergeGit(t, source, "commit", "-m", "feature")
	head := mergeGitOutput(t, source, "rev-parse", "HEAD")
	g := &mergeNoRebase{Client: gitpkg.New("git")}
	a.Git = g
	_, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, Target: "develop"})
	if err == nil || !strings.Contains(err.Error(), "unavailable worktree") || g.called {
		t.Fatal("missing worktree was not rejected before rebase", err)
	}
	if mergeGitOutput(t, source, "rev-parse", "HEAD") != head {
		t.Fatal("missing target changed source")
	}
}
func TestMergeSyncsManagedTargetWorktreeAndRecordsItsEvent(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	_ = repo
	target := createMergeFixtureItem(t, a, "managed-target", "slot-0003")
	targetPath := target.Checkout.Claim.Path
	branch := target.Checkout.Specification.Branch
	writeMergeFile(t, targetPath, "target.txt", "target commit\n")
	runMergeGit(t, targetPath, "add", ".")
	runMergeGit(t, targetPath, "commit", "-m", "target change")
	writeMergeFile(t, targetPath, "local.txt", "keep dirty target\n")
	writeMergeFile(t, source, "feature.txt", "feature\n")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, Target: branch})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Rebased || !result.TargetSynced || result.TargetManagedWorkItemID != target.ID || readMergeFile(t, targetPath, "feature.txt") != "feature\n" || readMergeFile(t, targetPath, "local.txt") != "keep dirty target\n" {
		t.Fatal("managed target not synchronized safely", result)
	}
	events, err := a.Store.(*mergeFixtureStore).ReadEvents(target.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Type == "checkout.updated_by_merge" {
			found = true
			if event.Data["source_item_id"] != item || event.Data["new_sha"] != result.Commit {
				t.Fatal("incorrect managed target event", event)
			}
		}
	}
	if !found {
		t.Fatal("managed target event missing")
	}
}
func TestMergeExplicitTargetWithoutWorktree(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	runMergeGit(t, repo, "branch", "develop")
	writeMergeFile(t, source, "feature.txt", "feature")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, Target: "develop"})
	if err != nil || !result.TargetAdvanced || result.TargetSynced || result.TargetWorktreePath != "" {
		t.Fatal(result, err)
	}
}
func TestMergeKeepRefusesSubtreeMerge(t *testing.T) {
	a, _, source, item := setupMergeWorkItem(t)
	g := &mergeNoRebase{Client: gitpkg.New("git")}
	a.Git = g
	writeMergeFile(t, source, "BUILD.bazel", "monorepo build\n")
	runMergeGit(t, source, "add", ".")
	runMergeGit(t, source, "commit", "-m", "monorepo build")
	vendor := t.TempDir()
	runMergeGit(t, vendor, "init", "-b", "main")
	runMergeGit(t, vendor, "config", "user.name", "Test")
	runMergeGit(t, vendor, "config", "user.email", "test@example.invalid")
	writeMergeFile(t, vendor, "BUILD.bazel", "vendor build\n")
	runMergeGit(t, vendor, "add", ".")
	runMergeGit(t, vendor, "commit", "-m", "vendor root")
	runMergeGit(t, source, "fetch", vendor, "main")
	runMergeGit(t, source, "merge", "--allow-unrelated-histories", "-s", "ours", "--no-commit", "FETCH_HEAD")
	runMergeGit(t, source, "read-tree", "--prefix=vendor/open3/", "-u", "FETCH_HEAD")
	runMergeGit(t, source, "commit", "-m", "Vendor subtree")
	head := mergeGitOutput(t, source, "rev-parse", "HEAD")
	parents := mergeGitOutput(t, source, "show", "-s", "--format=%P", "HEAD")
	if len(strings.Fields(parents)) != 2 {
		t.Fatal("not a subtree merge")
	}
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, Rebase: true})
	if err == nil || !strings.Contains(err.Error(), "linear history") || result.TargetAdvanced || g.called {
		t.Fatal(result, err)
	}
	if mergeGitOutput(t, source, "rev-parse", "HEAD") != head {
		t.Fatal("source changed")
	}
	if readMergeFile(t, source, "vendor/open3/BUILD.bazel") != "vendor build\n" {
		t.Fatal("subtree content changed")
	}
}

type mergeSyncFailure struct{ gitpkg.Client }

func (mergeSyncFailure) ReadTreeMergeUpdate(context.Context, string, string, string) error {
	return errors.New("injected target sync failure")
}
func TestMergeTargetSyncFailureRetainsPublicationAndSource(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "feature.txt", "retained")
	a.Git = mergeSyncFailure{gitpkg.New("git")}
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
	if err == nil || !result.TargetAdvanced || !result.Recorded || !result.SourceAdvanced {
		t.Fatal(result, err)
	}
	if mergeGitOutput(t, repo, "rev-parse", "main") != result.Commit || mergeGitOutput(t, source, "rev-parse", "HEAD") != result.Commit {
		t.Fatal("published result rolled back")
	}
}
func TestMergeRefusesCaptureInProgress(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	a.ReviewCaptures = app.NewReviewCaptureQueue(ctx, func(ctx context.Context, _ string) { close(entered); <-ctx.Done() })
	defer func() { cancel(); a.ReviewCaptures.Close() }()
	a.ReviewCaptures.Trigger(item)
	<-entered
	target := mergeGitOutput(t, repo, "rev-parse", "main")
	_, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
	cancel()
	if err == nil || !strings.Contains(err.Error(), "capture is in progress") {
		t.Fatal(err)
	}
	if mergeGitOutput(t, source, "rev-parse", "HEAD") != target {
		t.Fatal("capture refusal changed source")
	}
}
func TestMergeRejectsUnmergedIndexWithoutOperationMarker(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	base := mergeGitOutput(t, source, "rev-parse", "HEAD")
	writeMergeFile(t, source, "README.md", "source\n")
	runMergeGit(t, source, "add", ".")
	runMergeGit(t, source, "commit", "-m", "source")
	writeMergeFile(t, repo, "README.md", "target\n")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "target")
	runMergeGit(t, source, "read-tree", "-m", base, "HEAD", "main")
	before := mergeGitOutput(t, source, "ls-files", "--stage")
	if _, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item}); err == nil {
		t.Fatal("unmerged index accepted")
	}
	if mergeGitOutput(t, source, "ls-files", "--stage") != before {
		t.Fatal("unmerged index changed")
	}
}

func TestMergeProtectsIgnoredSourceAndDirtyTargetFiles(t *testing.T) {
	t.Run("ignored source", func(t *testing.T) {
		a, repo, source, item := setupMergeWorkItem(t)
		writeMergeFile(t, source, ".gitignore", "ignored.txt\n")
		runMergeGit(t, source, "add", ".gitignore")
		runMergeGit(t, source, "commit", "-m", "ignore local data")
		writeMergeFile(t, source, "ignored.txt", "local data\n")
		writeMergeFile(t, repo, "ignored.txt", "target data\n")
		runMergeGit(t, repo, "add", "ignored.txt")
		runMergeGit(t, repo, "commit", "-m", "start tracking path")
		before := mergeGitOutput(t, repo, "rev-parse", "main")
		if _, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item}); err == nil {
			t.Fatal("ignored source data overwritten")
		}
		if readMergeFile(t, source, "ignored.txt") != "local data\n" || mergeGitOutput(t, repo, "rev-parse", "main") != before {
			t.Fatal("unsafe rebase changed data")
		}
	})
	for _, overlap := range []bool{false, true} {
		name := "unrelated"
		if overlap {
			name = "overlap"
		}
		t.Run(name, func(t *testing.T) {
			a, repo, source, item := setupMergeWorkItem(t)
			writeMergeFile(t, source, "README.md", "source work\n")
			path := "local-note"
			if overlap {
				path = "README.md"
			}
			writeMergeFile(t, repo, path, "keep target work\n")
			before := mergeGitOutput(t, repo, "rev-parse", "main")
			_, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
			if overlap {
				if err == nil || mergeGitOutput(t, repo, "rev-parse", "main") != before {
					t.Fatal("overlapping dirty target changed")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if readMergeFile(t, repo, path) != "keep target work\n" {
				t.Fatal("target local work lost")
			}
		})
	}
}
func TestMergeRebaseNeverUpdatesOtherRefs(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "feature.txt", "feature")
	runMergeGit(t, source, "add", ".")
	runMergeGit(t, source, "commit", "-m", "feature")
	old := mergeGitOutput(t, source, "rev-parse", "HEAD")
	runMergeGit(t, source, "branch", "retained-ref", old)
	runMergeGit(t, source, "config", "rebase.updateRefs", "true")
	writeMergeFile(t, repo, "target.txt", "target")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "target")
	if _, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, Rebase: true}); err != nil {
		t.Fatal(err)
	}
	if mergeGitOutput(t, repo, "rev-parse", "retained-ref") != old {
		t.Fatal("rebase.updateRefs rewrote another branch")
	}
}
func TestMergeRefusesUnreviewedExcludedChanges(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	file, err := os.Create(filepath.Join(source, "large.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(gitpkg.SnapshotFileLimit + 1); err != nil {
		t.Fatal(err)
	}
	file.Close()
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
	if err == nil || !strings.Contains(err.Error(), "excluded") || result.TargetAdvanced || result.SourceCommitted {
		t.Fatal(result, err)
	}
	if mergeGitOutput(t, repo, "rev-parse", "main") != before {
		t.Fatal("target changed")
	}
	if info, err := os.Stat(filepath.Join(source, "large.bin")); err != nil || info.Size() != gitpkg.SnapshotFileLimit+1 {
		t.Fatal("excluded work lost", err)
	}
}

func mergeWorktreePaths(t *testing.T, repo string) string {
	t.Helper()
	var paths []string
	for _, line := range strings.Split(mergeGitOutput(t, repo, "worktree", "list", "--porcelain"), "\n") {
		if strings.HasPrefix(line, "worktree ") {
			paths = append(paths, line)
		}
	}
	return strings.Join(paths, "\n")
}

type mergeSourceMove struct {
	gitpkg.Client
	source string
}

func (g mergeSourceMove) StoreMerge(ctx context.Context, dir, base, input, head, target string, keep bool, message string) (gitpkg.StoreMergeResult, error) {
	result, err := g.Client.StoreMerge(ctx, dir, base, input, head, target, keep, message)
	if err != nil {
		return result, err
	}
	out, err := exec.CommandContext(ctx, "git", "-C", g.source, "commit", "--allow-empty", "-m", "concurrent source commit").CombinedOutput()
	if err != nil {
		return result, errors.New(string(out))
	}
	return result, nil
}
func TestMergeRejectsConcurrentSourceCommitWithoutReset(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "feature.txt", "retained leftover\n")
	a.Git = mergeSourceMove{Client: gitpkg.New("git"), source: source}
	target := mergeGitOutput(t, repo, "rev-parse", "main")
	_, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
	if err == nil || !strings.Contains(err.Error(), "source branch or HEAD changed") {
		t.Fatal(err)
	}
	if mergeGitOutput(t, source, "log", "-1", "--format=%s") != "concurrent source commit" || mergeGitOutput(t, repo, "rev-parse", "main") != target || readMergeFile(t, source, "feature.txt") != "retained leftover\n" {
		t.Fatal("concurrent source work reset or target moved")
	}
}

type mergeCancelled struct {
	gitpkg.Client
	cancel context.CancelFunc
}

func (g mergeCancelled) StoreMerge(ctx context.Context, dir, base, input, head, target string, keep bool, message string) (gitpkg.StoreMergeResult, error) {
	g.cancel()
	return gitpkg.StoreMergeResult{}, ctx.Err()
}
func TestMergeCancellationPreservesLeftoversWithoutTemporaryWorktree(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, repo, "target.txt", "target")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "advance")
	writeMergeFile(t, source, "leftover.txt", "keep")
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	worktrees := mergeWorktreePaths(t, repo)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Git = mergeCancelled{Client: gitpkg.New("git"), cancel: cancel}
	result, err := a.MergeWorkItem(ctx, app.MergeOptions{Selector: item})
	if err == nil || result.SourceCommitted || result.TargetAdvanced {
		t.Fatal(result, err)
	}
	if mergeGitOutput(t, repo, "rev-parse", "main") != before || mergeWorktreePaths(t, repo) != worktrees || readMergeFile(t, source, "leftover.txt") != "keep" {
		t.Fatal("cancellation lost source or leaked checkout")
	}
}
func TestMergeCommitsLeftoverKindsBeforeIntegration(t *testing.T) {
	for _, kind := range []string{"untracked", "unstaged", "staged", "mixed", "deleted", "renamed", "ignored", "ignored-only"} {
		t.Run(kind, func(t *testing.T) {
			a, repo, source, item := setupMergeWorkItem(t)
			wantPath, want := "README.md", "updated\n"
			switch kind {
			case "untracked":
				wantPath = "new.txt"
				writeMergeFile(t, source, wantPath, want)
			case "unstaged":
				writeMergeFile(t, source, wantPath, want)
			case "staged":
				writeMergeFile(t, source, wantPath, want)
				runMergeGit(t, source, "add", wantPath)
			case "mixed":
				writeMergeFile(t, source, wantPath, "staged\n")
				runMergeGit(t, source, "add", wantPath)
				writeMergeFile(t, source, wantPath, want)
			case "deleted":
				if err := os.Remove(source + "/README.md"); err != nil {
					t.Fatal(err)
				}
			case "renamed":
				runMergeGit(t, source, "mv", "README.md", "renamed.md")
				wantPath, want = "renamed.md", "initial\n"
			case "ignored", "ignored-only":
				writeMergeFile(t, source, ".gitignore", "local.bin\n")
				if kind == "ignored-only" {
					runMergeGit(t, source, "add", ".gitignore")
					runMergeGit(t, source, "commit", "-m", "ignore local data")
				}
				writeMergeFile(t, source, "local.bin", "keep local\n")
				wantPath, want = "README.md", "initial\n"
			}
			result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
			if err != nil {
				t.Fatal(err)
			}
			if mergeGitOutput(t, source, "status", "--porcelain") != "" {
				t.Fatal("leftovers not committed")
			}
			if kind == "deleted" {
				if _, err := os.Stat(repo + "/README.md"); !os.IsNotExist(err) {
					t.Fatal("deletion not integrated")
				}
			} else if readMergeFile(t, repo, wantPath) != want {
				t.Fatal("wrong integrated contents", kind, result)
			}
			if strings.HasPrefix(kind, "ignored") && readMergeFile(t, source, "local.bin") != "keep local\n" {
				t.Fatal("ignored data lost")
			}
		})
	}
}
func TestMergeOverlappingDirtyTargetAfterRebaseRetainsBothCheckouts(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "README.md", "source\n")
	writeMergeFile(t, repo, "target.txt", "target")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "advance target")
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	writeMergeFile(t, repo, "README.md", "keep target WIP\n")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item})
	if err == nil || !result.Rebased || result.TargetAdvanced {
		t.Fatal(result, err)
	}
	if mergeGitOutput(t, repo, "rev-parse", "main") != before || readMergeFile(t, repo, "README.md") != "keep target WIP\n" || readMergeFile(t, source, "README.md") != "source\n" {
		t.Fatal("overlap lost work")
	}
}

func captureMergeRevision(t *testing.T, a *app.App, item string) reviewcore.Revision {
	t.Helper()
	m, err := a.ResolveItem(context.Background(), app.ResolveOptions{Selector: item})
	if err != nil {
		t.Fatal(err)
	}
	id, err := model.NewID()
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.CaptureCheckpoint(context.Background(), app.CheckpointOptions{ResolveOptions: app.ResolveOptions{Selector: item}, CaptureID: id, ClaimID: m.Checkout.Claim.ID, ClaimGeneration: m.Checkout.Claim.Generation, Trigger: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	return result.Revision
}
func TestMergeSelectedRevisionFencesCheckoutContent(t *testing.T) {
	for _, kind := range []string{"dirty", "committed", "identical"} {
		t.Run(kind, func(t *testing.T) {
			a, repo, source, item := setupMergeWorkItem(t)
			writeMergeFile(t, source, "feature", "reviewed\n")
			runMergeGit(t, source, "add", ".")
			runMergeGit(t, source, "commit", "-m", "reviewed")
			revision := captureMergeRevision(t, a, item)
			if kind != "identical" {
				writeMergeFile(t, source, "feature", "changed\n")
			}
			if kind == "committed" {
				runMergeGit(t, source, "add", ".")
				runMergeGit(t, source, "commit", "-m", "unreviewed")
			}
			if kind == "identical" {
				runMergeGit(t, source, "commit", "--allow-empty", "-m", "same content")
			}
			before := mergeGitOutput(t, repo, "rev-parse", "main")
			result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, RevisionID: revision.ID})
			if kind == "identical" {
				if err != nil || result.RevisionID != revision.ID {
					t.Fatal(result, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "differs from revision") || mergeGitOutput(t, repo, "rev-parse", "main") != before {
				t.Fatal(result, err)
			}
			if readMergeFile(t, source, "feature") != "changed\n" {
				t.Fatal("refusal changed checkout")
			}
		})
	}
}
func TestMergeRecordsChangedPatchAndActor(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "feature", "same\n")
	runMergeGit(t, source, "add", ".")
	runMergeGit(t, source, "commit", "-m", "reviewed")
	revision := captureMergeRevision(t, a, item)
	// The target already contains the reviewed patch. Integration drops it.
	writeMergeFile(t, repo, "feature", "same\n")
	runMergeGit(t, repo, "add", ".")
	runMergeGit(t, repo, "commit", "-m", "equivalent upstream")
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, RevisionID: revision.ID, Actor: "item:merger"})
	if err != nil || !result.NotWhatWasReviewed {
		t.Fatal(result, err)
	}
	state, _ := a.ReviewRecords.LoadReview(context.Background(), item)
	if len(state.Merges) != 1 || !state.Merges[0].NotWhatWasReviewed || state.Merges[0].Actor != "item:merger" || state.Merges[0].Revision != revision.ID {
		t.Fatal(state.Merges)
	}
}
func TestMergeApprovalRequirements(t *testing.T) {
	for _, verdict := range []string{"missing", "approve", "request_changes", "withdraw_approval"} {
		t.Run(verdict, func(t *testing.T) {
			a, repo, source, item := setupMergeWorkItem(t)
			writeMergeFile(t, source, "feature", "reviewed\n")
			revision := captureMergeRevision(t, a, item)
			if verdict != "missing" {
				setMergeVerdict(t, a, context.Background(), item, revision.ID, "approve")
				if verdict != "approve" {
					setMergeVerdict(t, a, context.Background(), item, revision.ID, verdict)
				}
			}
			before := mergeGitOutput(t, repo, "rev-parse", "main")
			result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, RevisionID: revision.ID, Requirements: []reviewcore.Requirement{{}}})
			if verdict == "approve" {
				if err != nil || !result.Recorded {
					t.Fatal(result, err)
				}
			} else {
				var unmet *app.MergeApprovalError
				if !errors.As(err, &unmet) || unmet.RevisionID != revision.ID || len(unmet.Unmet) == 0 || result.TargetAdvanced || mergeGitOutput(t, repo, "rev-parse", "main") != before {
					t.Fatal(result, err)
				}
			}
		})
	}
}

func TestMergeResolvesRequirementsUnderOperationLock(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "feature", "reviewed\n")
	revision := captureMergeRevision(t, a, item)
	setMergeVerdict(t, a, context.Background(), item, revision.ID, "approve")
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	called := false
	result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{
		Selector: item, RevisionID: revision.ID, Requirements: []reviewcore.Requirement{{}},
		ResolveRequirements: func(context.Context) ([]reviewcore.Requirement, error) {
			called = true
			guard, err := lock.TryAcquire(a.Store.LockPath(item) + ".operation")
			if guard != nil {
				_ = guard.Release()
			}
			if !errors.Is(err, lock.ErrLocked) {
				return nil, fmt.Errorf("requirements resolved without operation lock: %v", err)
			}
			return []reviewcore.Requirement{{Reviewers: []string{"user:independent"}}}, nil
		},
	})
	var unmet *app.MergeApprovalError
	if !called || !errors.As(err, &unmet) || result.TargetAdvanced || mergeGitOutput(t, repo, "rev-parse", "main") != before {
		t.Fatal(called, result, err)
	}
}

func setMergeVerdict(t *testing.T, a *app.App, ctx context.Context, item, revision, verdict string) {
	t.Helper()
	if err := mutateMergeVerdict(a, ctx, item, revision, verdict); err != nil {
		t.Fatal(err)
	}
}

func mutateMergeVerdict(a *app.App, ctx context.Context, item, revision, verdict string) error {
	id, err := model.NewID()
	if err != nil {
		return err
	}
	_, err = a.MutateReview(ctx, app.ReviewMutationOptions{ResolveOptions: app.ResolveOptions{Selector: item}, Mutation: reviewcore.Mutation{OperationID: id, Kind: "intent", Revision: revision, Intent: verdict, Actor: "user:reviewer"}})
	return err
}

// The operation lock's contention select calls Done. Observing that call
// lets the test wait for actual contention instead of guessing with a sleep.
type mergeVerdictWaitContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *mergeVerdictWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

type mergePublishBarrier struct {
	gitpkg.Client
	beforePublish func() error
}

func (g mergePublishBarrier) PublishMergeRefs(ctx context.Context, dir, sourceRef, sourceOld, targetRef, targetOld, result string) error {
	if err := g.beforePublish(); err != nil {
		return err
	}
	return g.Client.PublishMergeRefs(ctx, dir, sourceRef, sourceOld, targetRef, targetOld, result)
}

func TestMergeSerializesConcurrentVerdictThroughPublication(t *testing.T) {
	a, repo, source, item := setupMergeWorkItem(t)
	writeMergeFile(t, source, "feature", "reviewed\n")
	revision := captureMergeRevision(t, a, item)
	setMergeVerdict(t, a, context.Background(), item, revision.ID, "approve")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	waiting := &mergeVerdictWaitContext{Context: ctx, waiting: make(chan struct{})}
	verdictDone := make(chan error, 1)
	before := mergeGitOutput(t, repo, "rev-parse", "main")
	a.Git = mergePublishBarrier{Client: gitpkg.New("git"), beforePublish: func() error {
		// Start request_changes after approval was checked, immediately
		// before publishing refs. It must wait for the merge's lock.
		go func() { verdictDone <- mutateMergeVerdict(a, waiting, item, revision.ID, "request_changes") }()
		select {
		case <-waiting.waiting:
		case err := <-verdictDone:
			return fmt.Errorf("verdict did not wait for merge publication: %v", err)
		case <-ctx.Done():
			return ctx.Err()
		}
		state, err := a.ReviewRecords.LoadReview(ctx, item)
		if err != nil {
			return err
		}
		if len(state.Unmet(revision.ID, []reviewcore.Requirement{{}})) != 0 || len(state.Merges) != 0 {
			return errors.New("verdict recorded before publication")
		}
		return nil
	}}
	result, err := a.MergeWorkItem(ctx, app.MergeOptions{Selector: item, RevisionID: revision.ID, Requirements: []reviewcore.Requirement{{}}})
	if err != nil || !result.TargetAdvanced || !result.Recorded {
		t.Fatal(result, err)
	}
	select {
	case err := <-verdictDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	state, err := a.ReviewRecords.LoadReview(ctx, item)
	if err != nil || len(state.Unmet(revision.ID, []reviewcore.Requirement{{}})) == 0 || len(state.Merges) != 1 || mergeGitOutput(t, repo, "rev-parse", "main") == before {
		t.Fatal(state, err)
	}
}

func TestMergeRequestConsentCheckedUnderLock(t *testing.T) {
	for _, kind := range []string{"missing", "different target", "different revision", "matching"} {
		t.Run(kind, func(t *testing.T) {
			a, repo, source, item := setupMergeWorkItem(t)
			writeMergeFile(t, source, "feature", "reviewed\n")
			revision := captureMergeRevision(t, a, item)
			records := a.ReviewRecords.(*mergeRecords)
			if kind != "missing" {
				request := reviewcore.Approval{ID: "a1", Revision: revision.ID, Kind: "request_review", Actor: "item:requester", Target: reviewcore.Target{Branch: "main", RepositoryID: records.state.RepositoryID}}
				if kind == "different target" {
					request.Target.Branch = "other"
				}
				if kind == "different revision" {
					request.Revision = "r999"
				}
				records.state.Approvals = append(records.state.Approvals, request)
			}
			before := mergeGitOutput(t, repo, "rev-parse", "main")
			result, err := a.MergeWorkItem(context.Background(), app.MergeOptions{Selector: item, RevisionID: revision.ID, Actor: "item:owner", RequireRequest: true})
			if kind == "matching" {
				if err != nil {
					t.Fatal(result, err)
				}
				state, _ := a.ReviewRecords.LoadReview(context.Background(), item)
				if state.OutstandingRequest() != nil || len(state.Approvals) != 1 || state.Approved(revision.ID) || state.Merges[0].Actor != "item:owner" || state.Merges[0].RequestID != "a1" {
					t.Fatal(state.Approvals)
				}
			} else if err == nil || result.TargetAdvanced || mergeGitOutput(t, repo, "rev-parse", "main") != before {
				t.Fatal(result, err)
			}
		})
	}
}
