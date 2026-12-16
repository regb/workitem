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

// Each reviewer's latest verdict stands; carrying copies those onto a
// rebased revision, naming where they were given, and the standing review
// is the latest revision that has any.
func TestVerdictsCarryAcrossARebaseAndStand(t *testing.T) {
	s := New("item", "repo")
	s.AddRevision(Revision{Tree: "t1", Base: "b1", Commit: "c1"})
	if _, ok := s.Standing(); ok {
		t.Fatal("no verdicts yet")
	}
	s.Approvals = append(s.Approvals,
		Approval{ID: "a1", Revision: "r1", Kind: "approve", Actor: "item:a", Message: "good"},
		Approval{ID: "a2", Revision: "r1", Kind: "request_review", Actor: "item:x"},
		Approval{ID: "a3", Revision: "r1", Kind: "approve", Actor: "user:b"},
		Approval{ID: "a4", Revision: "r1", Kind: "withdraw_approval", Actor: "user:b"},
		Approval{ID: "a5", Revision: "r1", Kind: "request_changes", Actor: "user:c"},
	)
	if verdicts := s.Verdicts("r1"); len(verdicts) != 2 || verdicts[0].Actor != "item:a" || verdicts[1].Kind != "request_changes" {
		t.Fatalf("standing verdicts: %v", verdicts)
	}
	if s.Approved("r1") {
		t.Fatal("a request for changes leaves the revision unapproved")
	}
	if _, ok := s.RebaseCandidate(Revision{Tree: "t2", Base: "b1"}); ok {
		t.Fatal("the same base is no rebase")
	}
	if _, ok := s.RebaseCandidate(Revision{Tree: "t2", Base: "b2", Excluded: []Exclusion{{Path: "a", Reason: "x"}}}); ok {
		t.Fatal("different exclusions are different content")
	}
	if last, ok := s.RebaseCandidate(Revision{Tree: "t2", Base: "b2"}); !ok || last.ID != "r1" {
		t.Fatalf("candidate: %v %v", last, ok)
	}
	s.AddRevision(Revision{Tree: "t2", Base: "b2"})
	if standing, _ := s.Standing(); standing.Revision != "r1" || standing.Current {
		t.Fatalf("verdicts on an older revision are not current: %v", standing)
	}
	if n := s.CarryVerdicts("r1", "r2"); n != 2 {
		t.Fatalf("carried %d", n)
	}
	s.AddRevision(Revision{Tree: "t3", Base: "b3"})
	if n := s.CarryVerdicts("r2", "r3"); n != 2 {
		t.Fatalf("carried again %d", n)
	}
	verdicts := s.Verdicts("r3")
	if len(verdicts) != 2 || verdicts[0].CarriedFrom != "r1" || verdicts[0].Message != "good" || verdicts[0].ID == "a1" {
		t.Fatalf("carried verdicts name where they were given: %v", verdicts)
	}
	if standing, _ := s.Standing(); standing.Revision != "r3" || !standing.Current || len(standing.Verdicts) != 2 {
		t.Fatalf("standing: %v", standing)
	}
	s.Approvals = append(s.Approvals, Approval{ID: "a99", Revision: "r3", Kind: "approve", Actor: "user:c"})
	if !s.Approved("r3") {
		t.Fatal("the request for changes was replaced by an approval")
	}
}
