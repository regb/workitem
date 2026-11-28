package daemonapi_test

import (
	"bytes"
	"slices"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// Exercise every milestone-1 route in sequence against the same host slot.
func TestHostSlotWorkspaceRoutes(t *testing.T) {
	f, item, checkout := workspacesCheckout(t)
	claim := checkout.Claim
	workspacesWrite(t, checkout, "slot.txt", "before\n")
	workspacesWrite(t, checkout, "slot.pdf", "%PDF-1.7\nslot\n")
	listed := call(t, f.Clients.Workspaces.ListWorkspaceFiles, &v1.ListWorkspaceFilesRequest{ItemId: item})
	if !slices.Contains(listed.Paths, "slot.txt") || listed.ClaimId != claim.Id {
		t.Fatal(listed)
	}
	read := call(t, f.Clients.Workspaces.GetWorkspaceFile, &v1.GetWorkspaceFileRequest{ItemId: item, Path: "slot.txt", ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation})
	saved := call(t, f.Clients.Workspaces.SaveWorkspaceFile, &v1.SaveWorkspaceFileRequest{ItemId: item, Path: "slot.txt", Content: "after\n", ExpectedSha256: read.File.Sha256, ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation})
	if saved.File.Content != "after\n" {
		t.Fatal(saved)
	}
	document := call(t, f.Clients.Workspaces.GetWorkspaceDocument, &v1.GetWorkspaceDocumentRequest{ItemId: item, Path: "slot.pdf", ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation})
	if !bytes.Equal(document.Content, []byte("%PDF-1.7\nslot\n")) {
		t.Fatal(document)
	}
	found := call(t, f.Clients.Workspaces.SearchWorkspaceFiles, &v1.SearchWorkspaceFilesRequest{ItemId: item, Query: "slot.txt"})
	if !slices.Contains(found.Paths, "slot.txt") {
		t.Fatal(found)
	}
	status := call(t, f.Clients.Workspaces.GetWorkspace, &v1.GetWorkspaceRequest{ItemId: item})
	if !status.Git.Dirty {
		t.Fatal(status)
	}
	committed := call(t, f.Clients.Workspaces.CommitWorkspace, &v1.CommitWorkspaceRequest{ItemId: item, Message: "Host slot routes"})
	if committed.Commit == "" {
		t.Fatal(committed)
	}
	job := apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: item, Command: "test -f slot.txt && test -f slot.pdf"}).Job)
	if job.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatal(job)
	}
	status = call(t, f.Clients.Workspaces.GetWorkspace, &v1.GetWorkspaceRequest{ItemId: item})
	if status.Git.Dirty || status.Git.Head != committed.Commit {
		t.Fatal(status)
	}
	call(t, f.Clients.Workspaces.ReleaseWorkspace, &v1.ReleaseWorkspaceRequest{ItemId: item})
	refused(t, connect.CodeFailedPrecondition, f.Clients.Workspaces.SearchWorkspaceFiles, &v1.SearchWorkspaceFilesRequest{ItemId: item})
}
