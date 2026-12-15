package review

import (
	"testing"
	"time"
)

func TestRevisionRetainsItsObservedUpstreamBase(t *testing.T) {
	s := New("item", "repo")
	s.AddRevision(Revision{Head: "head1", Base: "base1"})
	s.AddRevision(Revision{Head: "head2", Base: "base2"})
	if s.Base != "base2" || s.Revisions[0].Base != "base1" || s.Revisions[1].Base != "base2" {
		t.Fatalf("bases: %+v", s)
	}
}

func TestItemScopedReviewAndInformationalApproval(t *testing.T) {
	s := New("item", "repo")
	r := s.AddRevision(Revision{Head: "head", Commit: "snapshot", Tree: "tree", Ref: "private", Branch: "topic", Excluded: []Exclusion{{Path: "large", Reason: "size"}}})
	if r.ID != "r1" || r.Base != "head" {
		t.Fatal(r)
	}
	if _, err := s.Apply(Mutation{Kind: "intent", Revision: r.ID, Intent: "approve"}, time.Now()); err != nil || !s.Approved(r.ID) {
		t.Fatal("exclusions made approval unusable", err)
	}
	d, err := s.Apply(Mutation{Kind: "save_draft", Draft: Draft{Anchor: Anchor{Revision: r.ID}, Body: "Concern"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.Apply(Mutation{Kind: "publish", Revision: r.ID, DraftIDs: []string{d.Draft}}, time.Now())
	if err != nil || q.Round != "q1" || q.Threads[0] != "t1" {
		t.Fatal(q, err)
	}
	if _, err := s.Apply(Mutation{Kind: "reply", Revision: r.ID, Replies: []Reply{{Thread: "t1", Body: "Addressed", Addressed: true}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if s.Threads[0].Status() != "addressed" {
		t.Fatal("agent reply resolved reviewer concern")
	}
	if s.Base != "head" || s.Revisions[0].Base != "head" {
		t.Fatal("review base moved")
	}
}

// A capture is unchanged when the latest revision holds the same files and
// exclusions, whatever HEAD it was taken on; among identical revisions at
// the end, the latest one with a verdict is named.
func TestUnchangedNamesTheLatestRevisionOfTheSameContent(t *testing.T) {
	s := New("item", "repo")
	if _, ok := s.Unchanged(Revision{Tree: "t1"}); ok {
		t.Fatal("no revision yet")
	}
	s.AddRevision(Revision{Tree: "t1", Head: "h1"})
	s.AddRevision(Revision{Tree: "t2", Head: "h1", Excluded: []Exclusion{{Path: "a", Reason: "x"}, {Path: "b", Reason: "y"}}})
	if _, ok := s.Unchanged(Revision{Tree: "t1"}); ok {
		t.Fatal("only the latest revision counts")
	}
	if got, ok := s.Unchanged(Revision{Tree: "t2", Head: "h2", Excluded: []Exclusion{{Path: "b", Reason: "y"}, {Path: "a", Reason: "x"}}}); !ok || got.ID != "r2" {
		t.Fatalf("same files and exclusions on another HEAD: %v %v", got, ok)
	}
	for _, other := range [][]Exclusion{nil, {{Path: "a", Reason: "x"}}, {{Path: "a", Reason: "x"}, {Path: "b", Reason: "z"}}} {
		if _, ok := s.Unchanged(Revision{Tree: "t2", Excluded: other}); ok {
			t.Fatalf("different exclusions %v", other)
		}
	}
	if _, ok := s.Unchanged(Revision{}); ok {
		t.Fatal("an empty tree is never a match")
	}
	// Identical copies recorded before captures were reused.
	s.AddRevision(Revision{Tree: "t3"})
	s.AddRevision(Revision{Tree: "t3"})
	s.AddRevision(Revision{Tree: "t3"})
	if got, _ := s.Unchanged(Revision{Tree: "t3"}); got.ID != "r5" {
		t.Fatalf("without verdicts, the latest: %v", got)
	}
	s.Approvals = append(s.Approvals, Approval{Revision: "r3", Kind: "approve"}, Approval{Revision: "r4", Kind: "request_review"})
	if got, _ := s.Unchanged(Revision{Tree: "t3"}); got.ID != "r3" {
		t.Fatalf("the latest copy with a verdict: %v", got)
	}
}
