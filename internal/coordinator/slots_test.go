package coordinator

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
)

type testObservationSlot struct {
	path      string
	head      string
	branch    string
	status    string
	err       error
	snapshots int
	heads     int
	realGit   bool
}

func (s *testObservationSlot) Path() string     { return s.path }
func (s *testObservationSlot) HostPath() string { return s.path }
func (s *testObservationSlot) Ensure(context.Context) error {
	_, err := os.Stat(s.path)
	return err
}
func (s *testObservationSlot) Head(ctx context.Context) (string, error) {
	s.heads++
	if s.realGit {
		return gitpkg.New("git").RevParse(ctx, s.path, "HEAD")
	}
	return s.head, s.err
}
func (s *testObservationSlot) Snapshot(ctx context.Context) (string, string, string, error) {
	s.snapshots++
	if s.realGit {
		return gitpkg.New("git").WorktreeSnapshot(ctx, s.path)
	}
	return s.head, s.branch, s.status, s.err
}
func testObservationSlots(_ context.Context, m model.Manifest) (ObservationSlot, error) {
	if m.Checkout.Claim == nil {
		return nil, nil
	}
	return &testObservationSlot{path: m.Checkout.Claim.Path, realGit: true}, nil
}

func TestWorktreeObservationUsesSlotSnapshot(t *testing.T) {
	m := testManifest(importTestID, "slot", "Slot", time.Now().UTC())
	m.Checkout = model.Checkout{Specification: model.CheckoutSpecification{Kind: model.WorkspaceKindManagedSlot, Branch: "expected"}, ClaimGeneration: 1, Claim: &model.WorkspaceClaim{ID: "claim", Generation: 1, Path: "not-a-host-path", Executor: model.ExecutorLocal}}
	m.Repository.CreatedFromCommit = "base"
	slot := &testObservationSlot{path: t.TempDir(), head: "base", branch: "expected"}
	o := NewExternalObserver(nil, t.TempDir())
	o.slots.resolve = func(context.Context, model.Manifest) (ObservationSlot, error) { return slot, nil }
	got := o.observeWorktree(context.Background(), m)
	if got.Status != "clean" || got.Head != "base" || got.CheckoutPath != slot.path || slot.snapshots != 1 || slot.heads != 0 {
		t.Fatalf("observation=%+v slot=%+v", got, slot)
	}
	slot.status = "? dirty"
	if got := o.observeWorktree(context.Background(), m); got.Status != "changed" || !got.Dirty {
		t.Fatalf("dirty=%+v", got)
	}
	slot.err = errors.New("snapshot failed")
	if got := o.observeWorktree(context.Background(), m); got.Status != "problem" || got.Reason != "could not inspect checkout: snapshot failed" {
		t.Fatalf("failure=%+v", got)
	}
}

type nonHostObservationSlot struct{ *testObservationSlot }

func (nonHostObservationSlot) Path() string                 { return "/inside/slot" }
func (nonHostObservationSlot) HostPath() string             { return "" }
func (nonHostObservationSlot) Ensure(context.Context) error { return nil }

func TestObservationDoesNotRequireHostPath(t *testing.T) {
	m := testManifest(importTestID, "remote", "Remote", time.Now().UTC())
	m.Checkout = model.Checkout{Specification: model.CheckoutSpecification{Kind: model.WorkspaceKindManagedSlot, Branch: "expected"}, Claim: &model.WorkspaceClaim{ID: "claim", Generation: 1, Path: "/inside/slot"}}
	m.Repository.CreatedFromCommit = "base"
	slot := nonHostObservationSlot{&testObservationSlot{head: "base", branch: "expected"}}
	o := NewExternalObserver(nil, t.TempDir())
	o.slots.resolve = func(context.Context, model.Manifest) (ObservationSlot, error) { return slot, nil }
	if path, _ := o.checkoutKey(t.Context(), m); path != "/inside/slot" {
		t.Fatal(path)
	}
	if got := o.observeWorktree(t.Context(), m); got.Status != "clean" || got.CheckoutPath != "" || got.Head != "base" {
		t.Fatalf("observation=%+v", got)
	}
	if head := (&Server{observer: o}).worktreeHead(t.Context(), m); head != "base" {
		t.Fatal(head)
	}
}

func TestNoteHeadUsesSlotAndIgnoresReadFailures(t *testing.T) {
	m := testManifest(importTestID, "slot", "Slot", time.Now().UTC())
	m.Checkout.Claim = &model.WorkspaceClaim{ID: "claim", Generation: 1, Path: "not-a-host-path"}
	o := NewExternalObserver(nil, t.TempDir())
	s := &Server{observer: o}
	slot := &testObservationSlot{path: "slot-checkout", head: "note-head"}
	o.slots.resolve = func(ctx context.Context, _ model.Manifest) (ObservationSlot, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 3*time.Second {
			t.Fatal("missing note read timeout")
		}
		return slot, nil
	}
	if got := s.worktreeHead(context.Background(), m); got != "note-head" || slot.heads != 1 || slot.snapshots != 0 {
		t.Fatalf("head=%q slot=%+v", got, slot)
	}
	slot.err = errors.New("unreadable HEAD")
	if got := s.worktreeHead(context.Background(), m); got != "" {
		t.Fatalf("failed head=%q", got)
	}
	o.slots.resolve = func(context.Context, model.Manifest) (ObservationSlot, error) { return nil, errors.New("unavailable") }
	if got := s.worktreeHead(context.Background(), m); got != "" {
		t.Fatalf("unavailable head=%q", got)
	}
	m.Checkout.Claim = nil
	if got := s.worktreeHead(context.Background(), m); got != "" {
		t.Fatalf("absent head=%q", got)
	}
}
