package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestCLIAgentRequestsOwnerMerges(t *testing.T) {
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "test", "--from", f.source, "--local")
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", added.Repository.Id, "--title", "Requested work", "--start", "--agent-mode", "headless", "--prompt", "prepare work")
	item := started.Item.Id
	f.idle(item)
	var shown v1.GetItemResponse
	f.json(&shown, "show", item)
	if err := os.WriteFile(filepath.Join(shown.Item.Checkout.Claim.Path, "requested.txt"), []byte("requested\n"), 0600); err != nil {
		t.Fatal(err)
	}
	credentials, _ := filepath.Glob(filepath.Join(f.root, "state", "wi", "*", "items", item, "runtimes", "*", "credential"))
	if len(credentials) != 1 {
		t.Fatalf("agent credentials: %v", credentials)
	}
	agentMerge := func(args ...string) {
		t.Helper()
		cmd := exec.Command(f.wi, append([]string{"merge", "--item", item}, args...)...)
		cmd.Env = append(append([]string{}, f.env...), "WI_ITEM_CREDENTIAL_FILE="+credentials[0])
		cmd.Dir = f.root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("agent merge %v: %v %s", args, err, out)
		}
	}
	agentMerge("--request", "--message", "Owner-approved work")
	// An item is not ready while the work of its last turn is captured.
	f.idle(item)
	f.json(&shown, "show", item)
	if shown.Item.MergeRequest == nil || !shown.Observation.ReadyToMerge {
		t.Fatal(shown.String())
	}
	if out := string(f.run("list")); !strings.Contains(out, "NEEDS ATTENTION") || !strings.Contains(out, "ready to merge") || strings.Contains(out, "READY TO MERGE") {
		t.Fatal(out)
	}
	// The request is the item's merge action, with the command that merges.
	merges := 0
	for _, action := range shown.Observation.Actions {
		if action.Kind == v1.PendingActionKind_PENDING_ACTION_KIND_MERGE && action.Ref == shown.Item.MergeRequest.RevisionId {
			merges++
		}
	}
	if merges != 1 {
		t.Fatal(shown.Observation.String())
	}
	if out := string(f.run("show", item)); !strings.Contains(out, "Actions:") || !strings.Contains(out, "wi merge --item "+item) {
		t.Fatal(out)
	}
	// Withdrawal is a requester-only operation, and the CLI sends no merge job.
	agentMerge("--withdraw")
	f.json(&shown, "show", item)
	if shown.Item.MergeRequest != nil || shown.Observation.ReadyToMerge {
		t.Fatal(shown.String())
	}
	agentMerge("--request", "--message", "Owner-approved work")
	f.json(&shown, "show", item)
	revision := shown.Item.MergeRequest.RevisionId
	var merged v1.IntegrateItemResponse
	out := f.run("merge", "--item", item, "--local", "--json")
	if err := protojson.Unmarshal(out, &merged); err != nil {
		t.Fatal(err, string(out))
	}
	if merged.Job.GetIntegration().RevisionId != revision {
		t.Fatal(merged.String())
	}
	f.json(&shown, "show", item)
	if shown.Item.MergeRequest != nil {
		t.Fatal("request not consumed", shown.String())
	}
	var intent v1.GetReviewIntentResponse
	f.json(&intent, "review", "verdict", "--item", item, revision)
	approved := false
	for _, approval := range intent.Approvals {
		approved = approved || approval.Kind == v1.ApprovalKind_APPROVAL_KIND_APPROVE && approval.Actor == "user:operator"
	}
	if approved || intent.Approved {
		t.Fatal("merge invented a reviewer verdict", intent.String())
	}
}
