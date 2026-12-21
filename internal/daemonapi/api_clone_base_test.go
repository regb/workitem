package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// TestCreateItemCopiesBaseFromCallerClone covers wi new --base=COMMIT from
// an agent in a clone slot: a commit only its clone has is copied into the
// store as a checked bundle and pinned there; one the store has is used as
// is; a commit the clone lacks, or a slot that cannot be reached, fails the
// creation with an error that says so.
func TestCreateItemCopiesBaseFromCallerClone(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t, "clone-base")
	item, claim := f.start(t, "review", nil)
	checkout := claim.Path
	agent, _ := f.AgentClients(t, item.Id)
	branch := slotGit(t, checkout, "symbolic-ref", "--short", "HEAD")
	branchHead := f.store(t, "rev-parse", "refs/heads/"+branch)

	// The agent fetches work of its own and checks it out detached, as a
	// review does a pull request's head: two commits the store lacks.
	slotGit(t, checkout, "checkout", "-q", "--detach")
	writeFile(t, filepath.Join(checkout, "pr.txt"), "one\n")
	slotGit(t, checkout, "add", "pr.txt")
	slotGit(t, checkout, "commit", "-q", "-m", "pr one")
	writeFile(t, filepath.Join(checkout, "pr.txt"), "two\n")
	slotGit(t, checkout, "commit", "-q", "-am", "pr two")
	head := slotGit(t, checkout, "rev-parse", "HEAD")

	created, err := agent.Items.CreateItem(t.Context(), connect.NewRequest(&v1.CreateItemRequest{RepositoryId: f.repo, Title: "finder", Base: head}))
	if err != nil {
		t.Fatalf("create from a commit only the clone has: %v", err)
	}
	if got := created.Msg.Item.GetCreatedFromCommit(); got != head {
		t.Fatalf("created from %s, want %s", got, head)
	}
	if pinned := f.store(t, "rev-parse", "refs/wi/pins/"+head); pinned != head {
		t.Fatalf("pin %s, want %s", pinned, head)
	}
	if content := f.store(t, "show", head+":pr.txt"); content != "two" {
		t.Fatalf("copied tree: %q", content)
	}
	// Only the pin is new: the caller's branch did not move, and the
	// commit bundle's ref stays out of the store and the clone.
	if moved := f.store(t, "rev-parse", "refs/heads/"+branch); moved != branchHead {
		t.Fatalf("caller's branch moved from %s to %s", branchHead, moved)
	}
	if refs := f.store(t, "for-each-ref", "refs/wi/export/"); refs != "" {
		t.Fatalf("store has export refs:\n%s", refs)
	}
	if refs := slotGit(t, checkout, "for-each-ref", "refs/wi/export/commit"); refs != "" {
		t.Fatalf("clone kept the commit ref:\n%s", refs)
	}

	// A commit the store has needs no copy.
	main := f.store(t, "rev-parse", "refs/heads/main")
	copied, err := f.App().CopyBaseFromCheckout(t.Context(), item.Id, f.repo, main)
	if err != nil || copied {
		t.Fatalf("store's own commit: copied %v, %v", copied, err)
	}
	copied, err = f.App().CopyBaseFromCheckout(t.Context(), item.Id, f.repo, head)
	if err != nil || copied {
		t.Fatalf("already copied commit: copied %v, %v", copied, err)
	}
	if _, err := agent.Items.CreateItem(t.Context(), connect.NewRequest(&v1.CreateItemRequest{RepositoryId: f.repo, Title: "from main", Base: main})); err != nil {
		t.Fatalf("create from the store's commit: %v", err)
	}

	// A commit neither has fails with what the clone said.
	missing := strings.Repeat("ab", 20)
	_, err = agent.Items.CreateItem(t.Context(), connect.NewRequest(&v1.CreateItemRequest{RepositoryId: f.repo, Title: "missing", Base: missing}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "copy base "+missing) || !strings.Contains(err.Error(), "not in the slot's checkout") {
		t.Fatalf("missing commit: %v", err)
	}

	// The operator has no checkout to copy from: the store decides.
	writeFile(t, filepath.Join(checkout, "pr.txt"), "three\n")
	slotGit(t, checkout, "commit", "-q", "-am", "pr three")
	third := slotGit(t, checkout, "rev-parse", "HEAD")
	if _, err := f.Clients.Items.CreateItem(t.Context(), connect.NewRequest(&v1.CreateItemRequest{RepositoryId: f.repo, Title: "operator", Base: third})); err == nil {
		t.Fatal("the operator created an item from a commit only a clone has")
	}

	// A slot that cannot be reached fails the copy, and creates nothing.
	before := len(call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{States: []v1.ItemState{1, 2, 3}, IncludeDelegations: true}).Items)
	if err := os.RemoveAll(claim.Path); err != nil {
		t.Fatal(err)
	}
	_, err = agent.Items.CreateItem(t.Context(), connect.NewRequest(&v1.CreateItemRequest{RepositoryId: f.repo, Title: "unreachable", Base: third}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "copy base "+third) {
		t.Fatalf("unreachable slot: %v", err)
	}
	if after := len(call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{States: []v1.ItemState{1, 2, 3}, IncludeDelegations: true}).Items); after != before {
		t.Fatalf("items %d, then %d", before, after)
	}
}
