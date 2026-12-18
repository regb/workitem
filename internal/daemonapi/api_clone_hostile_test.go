package daemonapi_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/types/known/structpb"
)

// Hostile clone slots, on the directory driver: the slot's own Git replaced
// (apitest.DirectoryHostileGit), its export script failing, its slot gone.
// They seed the hostile tests of an isolating driver.

// hostileGit makes the slot of checkout run script instead of git for the
// commands the daemon runs there as git.
func hostileGit(t *testing.T, checkout, script string) {
	t.Helper()
	path := filepath.Join(filepath.Dir(checkout), apitest.DirectoryHostileGit)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func commitInSlot(t *testing.T, checkout, name string) string {
	t.Helper()
	writeFile(t, filepath.Join(checkout, name), name+"\n")
	slotGit(t, checkout, "add", name)
	slotGit(t, checkout, "commit", "-q", "-m", name)
	return slotGit(t, checkout, "rev-parse", "HEAD")
}

// A slot whose git prints without end: the daemon stops reading at its
// bound, stops the command, and fails the request; it does not collect it.
func TestCloneSlotUnboundedGitOutputIsRefused(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-unbounded")
	item, claim := f.start(t, "unbounded", nil)
	hostileGit(t, claim.Path, `case "$1" in ls-files|status) yes wi-unbounded-output; exit 0;; esac
exec git "$@"`)
	started := time.Now()
	err := refused(t, connect.CodeFailedPrecondition, f.Clients.Workspaces.ListWorkspaceFiles, &v1.ListWorkspaceFilesRequest{ItemId: item.Id})
	if !strings.Contains(err.Error(), "exceeds") {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 30*time.Second {
		t.Fatalf("refusal took %s", elapsed)
	}
	// Once the slot's git behaves, the slot is usable again.
	if err := os.Remove(filepath.Join(filepath.Dir(claim.Path), apitest.DirectoryHostileGit)); err != nil {
		t.Fatal(err)
	}
	call(t, f.Clients.Workspaces.ListWorkspaceFiles, &v1.ListWorkspaceFilesRequest{ItemId: item.Id})
}

// A slot whose git reports a head it did not export: what reaches a store
// ref is what the export carried, never the slot's word. The lie can only
// refuse the slot's own operations.
func TestCloneSlotHeadLieReachesNoRef(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-head-lie")
	item, claim := f.start(t, "liar", nil)
	checkout := claim.Path
	branch := slotGit(t, checkout, "symbolic-ref", "--short", "HEAD")
	main := f.store(t, "rev-parse", "refs/heads/main")
	real := commitInSlot(t, checkout, "work.txt")
	// The slot claims main's head, a commit the store knows, as its own.
	hostileGit(t, checkout, fmt.Sprintf(`if [ "$1" = rev-parse ] && [ "$3" = 'HEAD^{commit}' ]; then echo %s; exit 0; fi
exec git "$@"`, main))
	revision := call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: item.Id, CaptureId: "lie-capture", ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation}).Revision
	if revision.GetObservedHead() != real || f.store(t, "rev-parse", "refs/heads/"+branch) != real {
		t.Fatalf("revision head %s, branch %s; the export carried %s", revision.GetObservedHead(), f.store(t, "rev-parse", "refs/heads/"+branch), real)
	}
	committed := call(t, f.Clients.Workspaces.CommitWorkspace, &v1.CommitWorkspaceRequest{ItemId: item.Id, Message: "nothing"})
	if committed.Commit != "" && committed.Commit != real {
		t.Fatalf("commit reported %s", committed.Commit)
	}
	merged := f.integrate(t, &v1.IntegrateItemRequest{ItemId: item.Id, Local: true}, item.Id)
	if merged.State == v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal("merged on the word of a lying slot", merged)
	}
	if f.store(t, "rev-parse", "refs/heads/main") != main || f.store(t, "rev-parse", "refs/heads/"+branch) != real {
		t.Fatal("a refused merge moved a branch")
	}
	quarantine := "refs/wi/slot/" + item.Id + "/1/"
	for _, ref := range []string{"head", "base"} {
		if got := f.store(t, "rev-parse", quarantine+ref); got != real {
			t.Fatalf("%s is %s, not the exported %s", ref, got, real)
		}
	}
	// Honest again, it merges with the exported head.
	if err := os.Remove(filepath.Join(filepath.Dir(checkout), apitest.DirectoryHostileGit)); err != nil {
		t.Fatal(err)
	}
	merged = f.integrate(t, &v1.IntegrateItemRequest{ItemId: item.Id, Local: true}, item.Id)
	if merged.State != v1.JobState_JOB_STATE_SUCCEEDED || f.store(t, "show", "refs/heads/main:work.txt") != "work.txt" {
		t.Fatal(merged)
	}
}

// An export script that fails midway (git add cannot read a file) leaves
// no private index behind in the slot's Git directory.
func TestCloneExportFailureLeavesNoIndex(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-export-failure")
	item, claim := f.start(t, "failing export", nil)
	checkout := claim.Path
	unreadable := filepath.Join(checkout, "unreadable.txt")
	writeFile(t, unreadable, "secret\n")
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(unreadable, 0o644)
	err := refused(t, connect.CodeFailedPrecondition, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: item.Id, CaptureId: "failing", ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation})
	if !strings.Contains(err.Error(), "export") {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(checkout, ".git", "wi-export-index-*")); len(left) != 0 {
		t.Fatalf("export left %v", left)
	}
	if err := os.Chmod(unreadable, 0o644); err != nil {
		t.Fatal(err)
	}
	call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: item.Id, CaptureId: "passing", ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation})
}

// A clone slot that is gone cannot be checked. Closing refuses, unless
// forced: the claim is released without the slot, its refs stay so that its
// last export remains reachable, and the warning names that export.
func TestCloneForcedCloseOfUnreachableSlot(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-unreachable")
	item, claim := f.start(t, "unreachable", nil)
	checkout := claim.Path
	commitInSlot(t, checkout, "kept.txt")
	call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: item.Id, CaptureId: "before", ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation})
	quarantine := "refs/wi/slot/" + item.Id + "/1/"
	head, snapshot := f.store(t, "rev-parse", quarantine+"head"), f.store(t, "rev-parse", quarantine+"snapshot")
	if err := os.RemoveAll(filepath.Dir(checkout)); err != nil {
		t.Fatal(err)
	}
	job := apitest.WaitDone(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_ABANDONED}).Job)
	if job.State == v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal("closed without checking the slot", job)
	}
	job = apitest.WaitDone(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_ABANDONED, Force: true}).Job)
	if job.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal(job)
	}
	warnings := strings.Join(job.Warnings, "\n")
	if !strings.Contains(warnings, head) || !strings.Contains(warnings, snapshot) {
		t.Fatalf("warnings do not name the last export %s/%s:\n%s", head, snapshot, warnings)
	}
	if f.store(t, "rev-parse", quarantine+"head") != head || f.store(t, "rev-parse", quarantine+"snapshot") != snapshot {
		t.Fatal("the last export's refs were dropped")
	}
	got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item
	if got.State != v1.ItemState_ITEM_STATE_CLOSED || got.GetCheckout().GetClaim() != nil {
		t.Fatal(got)
	}
}

// The placement doctor of a clone profile runs the file helper in its
// throwaway slot and probes the store's object checks.
func TestPlacementDoctorChecksCloneMode(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-doctor")
	checks := func(f *apitest.Fixture) map[string]*v1.PlacementCheck {
		job := apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CheckPlacementProfile, &v1.CheckPlacementProfileRequest{Profile: "clone"}).Job)
		result := map[string]*v1.PlacementCheck{}
		for _, check := range job.GetPlacementCheck().GetChecks() {
			result[check.Name] = check
		}
		return result
	}
	got := checks(f.Fixture)
	for _, name := range []string{"file helper", "export checks"} {
		if !got[name].GetOk() || !got[name].GetRequired() {
			t.Fatalf("%s: %v", name, got[name])
		}
	}

	// Without agents the fixture's wi executable is absent: the helper
	// cannot run in the slot, and the doctor says so.
	directory := apitest.Command(t, "./internal/apitest/directory")
	temp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bare := apitest.New(t, apitest.WithConfig(fmt.Sprintf("[slot_drivers.directory]\ncommand=[%q]\n", directory)))
	settings, _ := structpb.NewStruct(map[string]any{"dir": filepath.Join(temp, "slots")})
	call(t, bare.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "clone", Driver: "directory", CheckoutMode: "clone", Config: settings}})
	if helper := checks(bare)["file helper"]; helper == nil || helper.Ok {
		t.Fatalf("an absent helper passed: %v", helper)
	}
}

// A forced close with destroy of a clone whose slot fails its checks
// destroys the slot rather than leave it as an orphan: the claim's refs
// keep its last export reachable. Without destroy, the slot is left.
func TestCloneForcedDestroyOfUncheckableSlot(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-uncheckable")
	breakSlot := func(title string) (*v1.Item, string, string) {
		item, claim := f.start(t, title, nil)
		commitInSlot(t, claim.Path, "kept.txt")
		call(t, f.Clients.Reviews.CaptureReviewRevision, &v1.CaptureReviewRevisionRequest{ItemId: item.Id, CaptureId: "before", ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation})
		record := filepath.Join(f.slots, claim.GetPlacement().GetSlotId())
		if !exists(record) {
			t.Fatalf("slot record %s is missing", record)
		}
		// The slot is still there for its driver, but its checkout cannot
		// be checked, as a VM whose filesystem went read-only.
		if err := os.RemoveAll(claim.Path); err != nil {
			t.Fatal(err)
		}
		return item, record, f.store(t, "rev-parse", "refs/wi/slot/"+item.Id+"/1/head")
	}

	item, record, head := breakSlot("destroyed")
	job := apitest.WaitDone(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_ABANDONED, Force: true, Destroy: true}).Job)
	if job.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal(job)
	}
	warnings := strings.Join(job.Warnings, "\n")
	if exists(record) || !strings.Contains(warnings, "released the clone slot without its checks") || !strings.Contains(warnings, "destroyed slot "+filepath.Base(record)) {
		t.Fatalf("the uncheckable slot was not destroyed:\n%s", warnings)
	}
	if f.store(t, "rev-parse", "refs/wi/slot/"+item.Id+"/1/head") != head || !strings.Contains(warnings, head) {
		t.Fatalf("the last export's refs were dropped:\n%s", warnings)
	}
	if got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item; got.State != v1.ItemState_ITEM_STATE_CLOSED || got.GetCheckout().GetClaim() != nil {
		t.Fatal(got)
	}

	item, record, _ = breakSlot("left")
	job = apitest.WaitDone(t, f.Clients, call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: item.Id, Resolution: v1.Resolution_RESOLUTION_ABANDONED, Force: true}).Job)
	if job.State != v1.JobState_JOB_STATE_SUCCEEDED || !exists(record) || !strings.Contains(strings.Join(job.Warnings, "\n"), "the slot remains for collection") {
		t.Fatalf("without destroy the slot was not left: %v", job)
	}
}
