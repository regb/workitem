package git

import (
	"context"
	"testing"
)

// A commit only a slot's refs reach is not reached by the store; once kept
// under its kept ref, it is. Keeping it again is a no-op, and a kept ref
// never moves.
func TestStoreReachesCommitAndKeepCommit(t *testing.T) {
	f := newExchangeFixture(t)
	g := New("git")
	ctx := context.Background()
	if reached, err := g.StoreReachesCommit(ctx, f.store, f.main); err != nil || !reached {
		t.Fatalf("main: %v %v", reached, err)
	}
	// A commit the store has, reached only by a slot's quarantine ref.
	runGit(t, f.store, nil, "update-ref", "refs/heads/scratch", f.main)
	tree := runGit(t, f.store, nil, "rev-parse", f.main+"^{tree}")
	loose := runGit(t, f.store, []byte("loose"), "commit-tree", tree, "-p", f.main)
	runGit(t, f.store, nil, "update-ref", f.refs.Head(), loose)
	if reached, err := g.StoreReachesCommit(ctx, f.store, loose); err != nil || reached {
		t.Fatalf("slot-only commit: %v %v", reached, err)
	}
	ref := KeptRef("01ITEM", loose)
	if err := g.KeepCommit(ctx, f.store, ref, loose); err != nil {
		t.Fatal(err)
	}
	if reached, err := g.StoreReachesCommit(ctx, f.store, loose); err != nil || !reached {
		t.Fatalf("kept commit: %v %v", reached, err)
	}
	if err := g.KeepCommit(ctx, f.store, ref, loose); err != nil {
		t.Fatalf("keeping again: %v", err)
	}
	if err := g.KeepCommit(ctx, f.store, ref, f.main); err == nil {
		t.Fatal("a kept ref moved")
	}
	if _, err := g.StoreReachesCommit(ctx, f.store, "HEAD"); err == nil {
		t.Fatal("a non-commit ID was accepted")
	}
}
