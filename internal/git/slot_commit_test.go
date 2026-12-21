package git

import (
	"context"
	"strings"
	"testing"
)

func TestFetchSlotCommitPinsOnlyThatCommit(t *testing.T) {
	f := newExchangeFixture(t)
	f.commitInSlot("b.txt")
	commit := f.commitInSlot("c.txt")
	runGit(t, f.slot, nil, "update-ref", ExportCommitRef, commit)
	before, objects := f.storeRefs(), f.storeObjects()
	g := New("git")
	ctx := context.Background()
	bundle := f.bundle(ExportCommitRef, "^"+f.main)

	// A bundle of another commit than the one asked for is refused, and
	// leaves nothing behind.
	if err := g.FetchSlotCommit(ctx, f.store, bundle, f.refs, f.main); err == nil || !strings.Contains(err.Error(), "carries") {
		t.Fatalf("other commit: %v", err)
	}
	if f.storeRefs() != before || f.storeObjects() != objects {
		t.Fatal("a refused bundle left refs or objects")
	}
	// A bundle carrying another ref is refused.
	runGit(t, f.slot, nil, "update-ref", ExportSnapshotRef, commit)
	if err := g.FetchSlotCommit(ctx, f.store, f.bundle(ExportSnapshotRef, "^"+f.main), f.refs, commit); err == nil {
		t.Fatal("a snapshot bundle was accepted as a commit")
	}

	if err := g.FetchSlotCommit(ctx, f.store, bundle, f.refs, commit); err != nil {
		t.Fatal(err)
	}
	if pinned, _ := g.StoreRef(ctx, f.store, PinRef(commit)); pinned != commit {
		t.Fatalf("pin %q", pinned)
	}
	for _, line := range strings.Split(f.storeRefs(), "\n") {
		if !strings.Contains(before, line) && !strings.HasPrefix(line, PinRef(commit)+" ") {
			t.Fatalf("copy changed %s", line)
		}
	}
	// Again: the pin is already there, for the same commit.
	if err := g.FetchSlotCommit(ctx, f.store, bundle, f.refs, commit); err != nil {
		t.Fatalf("second copy: %v", err)
	}
}
