package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

func TestMergeRejectsConflictingFlagsBeforeContactingDaemon(t *testing.T) {
	for _, args := range [][]string{
		{"--request", "--withdraw"},
		{"--request", "--revision", "r1"},
		{"--request", "--local"},
		{"--withdraw", "--target", "main"},
		{"--item", "a", "b"},
		{"a", "b"},
		{"--request", "--approved"},
		{"--withdraw", "--by", "reviewer"},
		{"--withdraw", "--message", "no"},
		{"--withdraw", "--revision", "r1"},
		{"--rebase", "--message", "no"},
		{"--rebase", "--message-file", "-"},
		{"--message", "no", "--message-file", "-"},
		{"--withdraw", "--message-file", "-"},
		{"--request", "--message-file", "missing.md"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			err := rpcMerge(context.Background(), args, Config{Stdout: io.Discard, Stderr: io.Discard, Stdin: strings.NewReader("Subject\n"), CWD: t.TempDir()}, false)
			if err == nil {
				t.Fatal("accepted conflicting merge flags")
			}
		})
	}
	// A message file of blank lines is no message.
	err := rpcMerge(context.Background(), []string{"--request", "--message-file", "-"}, Config{Stdout: io.Discard, Stderr: io.Discard, Stdin: strings.NewReader("\n  \n")}, false)
	if err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("an empty message file: %v", err)
	}
}

func TestClientMergeRequestWithdrawAndRevision(t *testing.T) {
	f := newClientFixture(t)
	item := f.create(t, "Requested CLI work")
	ctx := t.Context()
	if _, err := f.api.Clients.Items.SetItemState(ctx, connect.NewRequest(&v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})); err != nil {
		t.Fatal(err)
	}
	ensured, err := f.api.Clients.Workspaces.EnsureWorkspace(ctx, connect.NewRequest(&v1.EnsureWorkspaceRequest{ItemId: item.Id}))
	if err != nil {
		t.Fatal(err)
	}
	apitest.Wait(t, f.api.Clients, ensured.Msg.Job)
	shown, err := f.api.Clients.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: item.Id}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shown.Msg.Item.Checkout.Claim.Path, "cli.txt"), []byte("CLI\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.run(t, "merge", "--item", item.Id, "--request", "--message", "Requested CLI squash", "--json")
	f.decode(t, f.run(t, "show", item.Id, "--json"), shown.Msg)
	if request := shown.Msg.Item.MergeRequest; request == nil || request.Message != "Requested CLI squash" || !shown.Msg.Observation.ReadyToMerge {
		t.Fatal(shown.Msg)
	}
	if out := f.run(t, "list", "--no-agent"); !strings.Contains(out, "ready to merge") || strings.Contains(out, "READY TO MERGE") {
		t.Fatal(out)
	}
	if out := f.run(t, "show", item.Id); !strings.Contains(out, "Actions:\n  merge ") || !strings.Contains(out, "merge "+shown.Msg.Item.MergeRequest.RevisionId) || !strings.Contains(out, "wi merge --item "+item.Id) {
		t.Fatal(out)
	}
	// A message from a file keeps its subject and body; one from standard
	// input as well.
	const full = "Add the CLI file\n\nIt holds what the CLI wrote, so the merge\nhas a body as well as a subject."
	if err := os.WriteFile(filepath.Join(f.cfg.CWD, "MERGE_MESSAGE.md"), []byte("\n"+full+"\n\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.run(t, "merge", "--item", item.Id, "--request", "--message-file", "MERGE_MESSAGE.md", "--json")
	f.decode(t, f.run(t, "show", item.Id, "--json"), shown.Msg)
	if request := shown.Msg.Item.MergeRequest; request == nil || request.Message != full {
		t.Fatalf("request from a file: %q", shown.Msg.Item.MergeRequest.GetMessage())
	}
	f.cfg.Stdin = strings.NewReader("From standard input\n\nBody.\n")
	f.run(t, "merge", "--item", item.Id, "--request", "--message-file", "-", "--json")
	f.decode(t, f.run(t, "show", item.Id, "--json"), shown.Msg)
	if request := shown.Msg.Item.MergeRequest; request == nil || request.Message != "From standard input\n\nBody." {
		t.Fatalf("request from standard input: %q", shown.Msg.Item.MergeRequest.GetMessage())
	}
	f.run(t, "merge", "--item", item.Id, "--withdraw", "--json")
	f.decode(t, f.run(t, "show", item.Id, "--json"), shown.Msg)
	if shown.Msg.Item.MergeRequest != nil {
		t.Fatal(shown.Msg)
	}
	f.run(t, "merge", "--item", item.Id, "--request", "--rebase", "--json")
	f.decode(t, f.run(t, "show", item.Id, "--json"), shown.Msg)
	if !shown.Msg.Item.MergeRequest.Rebase {
		t.Fatal(shown.Msg)
	}
	revision := shown.Msg.Item.MergeRequest.RevisionId
	var merged v1.IntegrateItemResponse
	f.decode(t, f.run(t, "merge", item.Id, "--revision", revision, "--local", "--json"), &merged)
	if merged.Job.GetIntegration().RevisionId != revision {
		t.Fatal(&merged)
	}
}
