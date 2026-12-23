package daemonapi_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/types/known/structpb"
)

// cloneFixture is a daemon with a clone profile on the directory test driver.
// The driver isolates nothing, so a test can act as the agent by writing in
// the slot's directory; the daemon itself reaches it only through the
// driver's exec.
type cloneFixture struct {
	*apitest.Fixture
	repo, slots string
}

func newCloneFixture(t *testing.T, name string) cloneFixture {
	t.Helper()
	directory := apitest.Command(t, "./internal/apitest/directory")
	// Made before the daemon, so that it is removed after the daemon closed:
	// cleanups run last first, and the slots must outlive everything the
	// daemon still does in them.
	temp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := apitest.New(t, apitest.WithAgents(), apitest.WithConfig(fmt.Sprintf("[slot_drivers.directory]\ncommand=[%q]\n", directory)))
	repo := f.Repository(t, name)
	slots := filepath.Join(temp, "slots")
	settings, _ := structpb.NewStruct(map[string]any{"dir": slots})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "clone", Driver: "directory", CheckoutMode: "clone", Config: settings}})
	return cloneFixture{Fixture: f, repo: repo, slots: slots}
}

// start creates an active item on the clone profile and claims its slot.
func (f cloneFixture) start(t *testing.T, title string, upstream *v1.ItemUpstream) (*v1.Item, *v1.WorkspaceClaim) {
	t.Helper()
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: f.repo, Title: title, PlacementProfile: "clone", Upstream: upstream}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	claim := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true}).Checkout.Claim
	return item, claim
}

// integrate merges once the items' automatic captures, which refuse a merge,
// have finished. An agent's turn, such as one answering a notice, can queue
// another capture after the wait; a merge refused only for that is retried.
func (f cloneFixture) integrate(t *testing.T, request *v1.IntegrateItemRequest, items ...string) *v1.Job {
	t.Helper()
	for attempt := 0; ; attempt++ {
		for _, item := range items {
			eventually(t, "settlement capture", func() bool {
				return !call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item}).GetObservation().GetCapturing()
			})
		}
		job := apitest.WaitDone(t, f.Clients, call(t, f.Clients.Repositories.IntegrateItem, request).Job)
		if attempt < 5 && job.State == v1.JobState_JOB_STATE_FAILED && (strings.Contains(job.Error, "code capture is in progress") || strings.Contains(job.Error, "agent is busy")) {
			// A refused export has its agent told to rebase, which is a turn.
			for _, item := range items {
				eventually(t, "the end of the agent's turn", func() bool {
					return call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item}).GetObservation().GetAgentStatus() != v1.AgentStatus_AGENT_STATUS_BUSY
				})
			}
			continue
		}
		return job
	}
}

// store runs Git on the owned store.
func (f cloneFixture) store(t *testing.T, args ...string) string {
	t.Helper()
	root := filepath.Join(f.Root, "data", "wi", "repositories")
	stores, _ := filepath.Glob(filepath.Join(root, "*", "git"))
	if len(stores) == 0 {
		stores, _ = filepath.Glob(filepath.Join(root, "*"))
	}
	if len(stores) != 1 {
		t.Fatalf("stores: %v", stores)
	}
	return gitIn(t, "--git-dir", stores[0], args...)
}

// slotGit runs Git in a clone as its agent would.
func slotGit(t *testing.T, checkout string, args ...string) string {
	t.Helper()
	return gitIn(t, "-C", checkout, args...)
}

func gitIn(t *testing.T, flag, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{flag, dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Agent", "GIT_AUTHOR_EMAIL=agent@example.invalid", "GIT_COMMITTER_NAME=Agent", "GIT_COMMITTER_EMAIL=agent@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCloneSlotReadersWithoutHostWorktree covers the readers of a clone
// checkout: no host worktree, no remote, files through the slot, a link out
// of the checkout leading nowhere, uncommitted changes from the latest
// export with its time, review capture as an export into quarantine refs,
// commit then export, and release.
func TestCloneSlotReadersWithoutHostWorktree(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-readers")
	item, claim := f.start(t, "clone work", nil)
	placement := claim.GetPlacement()
	if placement.GetCheckoutMode() != "clone" || claim.HostPath != "" || !strings.HasPrefix(claim.Path, f.slots) || filepath.Base(claim.Path) != "checkout" {
		t.Fatal(claim)
	}
	checkout := claim.Path
	branch := slotGit(t, checkout, "symbolic-ref", "--short", "HEAD")
	// The clone has no remote; it sees its own branch and the integration
	// branch as read-only origin refs. The store has no worktree for it.
	if remotes := slotGit(t, checkout, "remote"); remotes != "" {
		t.Fatalf("clone has remotes: %q", remotes)
	}
	if self, main := slotGit(t, checkout, "rev-parse", "origin/self"), slotGit(t, checkout, "rev-parse", "origin/main"); self != main {
		t.Fatalf("origin/self %s, origin/main %s", self, main)
	}
	if worktrees := f.store(t, "worktree", "list", "--porcelain"); strings.Contains(worktrees, branch) {
		t.Fatalf("store has a worktree for the clone's branch:\n%s", worktrees)
	}

	// The agent works in its clone: a tracked file and a link out of it.
	outside := filepath.Join(t.TempDir(), "secret.txt")
	writeFile(t, outside, "host secret\n")
	writeFile(t, filepath.Join(checkout, "notes.txt"), "first\n")
	if err := os.Symlink(outside, filepath.Join(checkout, "leak.txt")); err != nil {
		t.Fatal(err)
	}
	listed := call(t, f.Clients.Workspaces.ListWorkspaceFiles, &v1.ListWorkspaceFilesRequest{ItemId: item.Id})
	if !contains(listed.Paths, "notes.txt") {
		t.Fatal(listed.Paths)
	}
	read := call(t, f.Clients.Workspaces.GetWorkspaceFile, &v1.GetWorkspaceFileRequest{ItemId: item.Id, Path: "notes.txt", ExpectedClaimId: listed.ClaimId, ExpectedClaimGeneration: listed.ClaimGeneration})
	if read.File.GetContent() != "first\n" {
		t.Fatal(read)
	}
	if leaked, err := f.Clients.Workspaces.GetWorkspaceFile(t.Context(), connect.NewRequest(&v1.GetWorkspaceFileRequest{ItemId: item.Id, Path: "leak.txt", ExpectedClaimId: listed.ClaimId, ExpectedClaimGeneration: listed.ClaimGeneration})); err == nil && strings.Contains(leaked.Msg.File.GetContent(), "host secret") {
		t.Fatal("a link out of the clone was followed")
	}
	saved := call(t, f.Clients.Workspaces.SaveWorkspaceFile, &v1.SaveWorkspaceFileRequest{ItemId: item.Id, Path: "notes.txt", Content: "second\n", ExpectedSha256: read.File.GetSha256(), ExpectedClaimId: listed.ClaimId, ExpectedClaimGeneration: listed.ClaimGeneration})
	if data, _ := os.ReadFile(filepath.Join(checkout, "notes.txt")); string(data) != "second\n" || saved.File.GetContent() != "second\n" {
		t.Fatalf("saved %q", data)
	}
	if err := os.Remove(filepath.Join(checkout, "leak.txt")); err != nil {
		t.Fatal(err)
	}

	// The agent rewrites its clone's hooks and configuration. wi's exchange
	// with the slot (export, import) runs none of them, and the store is
	// not affected. A commit wi makes in the slot runs the slot's hooks, in
	// the slot, as any commit there does.
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hooks := filepath.Join(checkout, ".git", "evil-hooks")
	for _, hook := range []string{"pre-commit", "post-commit", "post-checkout", "reference-transaction", "pre-auto-gc"} {
		writeFile(t, filepath.Join(hooks, hook), "#!/bin/sh\necho "+hook+" >> "+marker+"\n")
		if err := os.Chmod(filepath.Join(hooks, hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	slotGit(t, checkout, "config", "core.hooksPath", hooks)
	slotGit(t, checkout, "config", "remote.origin.url", f.store(t, "rev-parse", "--absolute-git-dir"))

	// Before any export, the changes are not known yet.
	changes := call(t, f.Clients.Workspaces.GetUncommittedChanges, &v1.GetUncommittedChangesRequest{ItemId: item.Id})
	if len(changes.Files) != 0 || changes.AsOf != nil {
		t.Fatal(changes)
	}
	captured := call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: item.Id, CaptureId: "clone-capture", ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation}).Revision
	if captured == nil {
		t.Fatal("no revision")
	}
	quarantine := "refs/wi/slot/" + item.Id + "/1/"
	snapshot := f.store(t, "rev-parse", quarantine+"snapshot")
	if f.store(t, "rev-parse", quarantine+"head") != slotGit(t, checkout, "rev-parse", "HEAD") || f.store(t, "show", snapshot+":notes.txt") != "second" {
		t.Fatal("export did not reach the quarantine refs")
	}
	changes = call(t, f.Clients.Workspaces.GetUncommittedChanges, &v1.GetUncommittedChangesRequest{ItemId: item.Id})
	if !contains(changes.Files, "notes.txt") || changes.AsOf == nil {
		t.Fatal(changes)
	}
	if _, err := os.Stat(marker); err == nil {
		data, _ := os.ReadFile(marker)
		t.Fatalf("slot hooks ran for the export: %s", data)
	}

	// Commit runs in the slot, then exports: the item's branch holds it.
	committed := call(t, f.Clients.Workspaces.CommitWorkspace, &v1.CommitWorkspaceRequest{ItemId: item.Id, Message: "clone commit"})
	head := slotGit(t, checkout, "rev-parse", "HEAD")
	if committed.Commit == "" || f.store(t, "rev-parse", "refs/heads/"+branch) != head || f.store(t, "show", head+":notes.txt") != "second" {
		t.Fatalf("commit %v; slot %s; store %s", committed, head, f.store(t, "rev-parse", "refs/heads/"+branch))
	}
	// Amending rewrites the slot's own commit, and the export moves the
	// item's branch to it.
	if err := os.WriteFile(filepath.Join(checkout, "amended.txt"), []byte("amended\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	amended := call(t, f.Clients.Workspaces.CommitWorkspace, &v1.CommitWorkspaceRequest{ItemId: item.Id, Amend: true, Message: "clone commit, amended"})
	if head = slotGit(t, checkout, "rev-parse", "HEAD"); amended.Commit != head || f.store(t, "rev-parse", "refs/heads/"+branch) != head || f.store(t, "log", "-1", "--format=%s", head) != "clone commit, amended" || f.store(t, "show", head+":amended.txt") != "amended" {
		t.Fatalf("amend %v; slot %s; store %s", amended, head, f.store(t, "rev-parse", "refs/heads/"+branch))
	}
	if hooksPath := f.store(t, "config", "--default", "", "core.hooksPath"); hooksPath != "" {
		t.Fatalf("store hooks path %q", hooksPath)
	}
	changes = call(t, f.Clients.Workspaces.GetUncommittedChanges, &v1.GetUncommittedChangesRequest{ItemId: item.Id})
	if len(changes.Files) != 0 {
		t.Fatal(changes)
	}

	// Close with destroy releases the slot: the driver's directory and the
	// quarantine refs go; the item's branch keeps the work.
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_COMPLETED, Destroy: true}).Job)
	if _, err := os.Stat(checkout); !os.IsNotExist(err) {
		t.Fatalf("slot remains: %v", err)
	}
	if refs := f.store(t, "for-each-ref", "refs/wi/slot/"); refs != "" {
		t.Fatalf("slot refs remain:\n%s", refs)
	}
	if f.store(t, "rev-parse", "refs/heads/"+branch) != head {
		t.Fatal("branch lost the work")
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// TestCloneSlotMergesFenceAndRefresh merges a clone item into its parent's
// branch, which is checked out in the parent's clone slot with commits it
// has not exported: the parent is exported first, the merge happens in the
// store, and the result is imported into both slots. It then moves the
// parent's branch behind its slot's back: the export fence keeps the slot's
// commits out of the branch until the slot is rebased onto origin/self.
func TestCloneSlotMergesFenceAndRefresh(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-merges")
	parent, parentClaim := f.start(t, "parent", nil)
	child, childClaim := f.start(t, "child", &v1.ItemUpstream{Target: &v1.ItemUpstream_ItemId{ItemId: parent.Id}})
	parentCheckout, childCheckout := parentClaim.Path, childClaim.Path
	parentBranch := slotGit(t, parentCheckout, "symbolic-ref", "--short", "HEAD")
	childBranch := slotGit(t, childCheckout, "symbolic-ref", "--short", "HEAD")
	if slotGit(t, childCheckout, "rev-parse", "origin/upstream") != f.store(t, "rev-parse", "refs/heads/"+parentBranch) {
		t.Fatal("the child does not see its upstream")
	}

	// The parent commits in its slot and does not export.
	writeFile(t, filepath.Join(parentCheckout, "parent.txt"), "parent\n")
	slotGit(t, parentCheckout, "add", "parent.txt")
	slotGit(t, parentCheckout, "commit", "-q", "-m", "parent work")
	parentLocal := slotGit(t, parentCheckout, "rev-parse", "HEAD")
	// The parent also has uncommitted work that the merge does not touch.
	writeFile(t, filepath.Join(parentCheckout, "draft.txt"), "draft\n")

	writeFile(t, filepath.Join(childCheckout, "child.txt"), "child\n")
	slotGit(t, childCheckout, "add", "child.txt")
	slotGit(t, childCheckout, "commit", "-q", "-m", "child work")
	call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: child.Id, CaptureId: "child-capture", ExpectedClaimId: childClaim.Id, ExpectedClaimGeneration: childClaim.Generation})
	merged := f.integrate(t, &v1.IntegrateItemRequest{ItemId: child.Id, TargetBranch: parentBranch, Local: true}, child.Id, parent.Id)
	if merged.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal(merged)
	}
	final := f.store(t, "rev-parse", "refs/heads/"+parentBranch)
	// The parent's unexported commit is in the merge; nothing was lost.
	if !isAncestor(t, f, parentLocal, final) || f.store(t, "show", final+":child.txt") != "child" {
		t.Fatalf("merge result %s lacks the parent's commit or the child's file", final)
	}
	// Both slots got the result: the parent advanced in place, keeping its
	// uncommitted draft; the child's branch is the merged one.
	if slotGit(t, parentCheckout, "rev-parse", "HEAD") != final {
		t.Fatal("the parent's slot did not advance")
	}
	if data, _ := os.ReadFile(filepath.Join(parentCheckout, "child.txt")); string(data) != "child\n" {
		t.Fatalf("parent checkout child.txt %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(parentCheckout, "draft.txt")); string(data) != "draft\n" {
		t.Fatal("the parent's uncommitted work was lost")
	}
	if slotGit(t, childCheckout, "rev-parse", "HEAD") != f.store(t, "rev-parse", "refs/heads/"+childBranch) {
		t.Fatal("the child's slot did not import its merged branch")
	}
	// The child sees its upstream's new head.
	eventually(t, "child upstream refresh", func() bool {
		return gitIn(t, "-C", childCheckout, "rev-parse", "origin/upstream") == final
	})

	// The store moves the parent's branch behind its slot's back while the
	// parent commits again in its slot.
	if err := os.Remove(filepath.Join(parentCheckout, "draft.txt")); err != nil {
		t.Fatal(err)
	}
	moved := f.store(t, "commit-tree", final+"^{tree}", "-p", final, "-m", "moved in the store")
	f.store(t, "update-ref", "refs/heads/"+parentBranch, moved, final)
	writeFile(t, filepath.Join(parentCheckout, "later.txt"), "later\n")
	slotGit(t, parentCheckout, "add", "later.txt")
	slotGit(t, parentCheckout, "commit", "-q", "-m", "later work")
	later := slotGit(t, parentCheckout, "rev-parse", "HEAD")
	call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: parent.Id, CaptureId: "parent-fenced", ExpectedClaimId: parentClaim.Id, ExpectedClaimGeneration: parentClaim.Generation})
	if f.store(t, "rev-parse", "refs/heads/"+parentBranch) != moved {
		t.Fatal("an export overwrote what the store moved")
	}
	if f.store(t, "rev-parse", "refs/wi/slot/"+parent.Id+"/1/head") != later {
		t.Fatal("the fenced export did not keep the slot's commits in quarantine")
	}
	// The slot sees the store's head as origin/self; once rebased onto it,
	// exports move the branch again.
	eventually(t, "origin/self refresh", func() bool {
		return gitIn(t, "-C", parentCheckout, "rev-parse", "origin/self") == moved
	})
	slotGit(t, parentCheckout, "rebase", "-q", "origin/self")
	rebased := slotGit(t, parentCheckout, "rev-parse", "HEAD")
	call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: parent.Id, CaptureId: "parent-rebased", ExpectedClaimId: parentClaim.Id, ExpectedClaimGeneration: parentClaim.Generation})
	if f.store(t, "rev-parse", "refs/heads/"+parentBranch) != rebased {
		t.Fatal("the rebased slot did not move its branch")
	}

	// The parent merges into the integration branch from its clone.
	merged = f.integrate(t, &v1.IntegrateItemRequest{ItemId: parent.Id, Local: true}, parent.Id)
	if merged.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal(merged)
	}
	for _, name := range []string{"parent.txt", "child.txt", "later.txt"} {
		if f.store(t, "show", "refs/heads/main:"+name) == "" {
			t.Fatalf("main lacks %s", name)
		}
	}
	if slotGit(t, parentCheckout, "rev-parse", "HEAD") != f.store(t, "rev-parse", "refs/heads/"+parentBranch) {
		t.Fatal("the parent's slot did not import its merged branch")
	}
}

func isAncestor(t *testing.T, f cloneFixture, ancestor, descendant string) bool {
	t.Helper()
	root := filepath.Join(f.Root, "data", "wi", "repositories")
	stores, _ := filepath.Glob(filepath.Join(root, "*", "git"))
	if len(stores) == 0 {
		stores, _ = filepath.Glob(filepath.Join(root, "*"))
	}
	return exec.Command("git", "--git-dir", stores[0], "merge-base", "--is-ancestor", ancestor, descendant).Run() == nil
}
