package review

import (
	"encoding/json"
	"testing"
	"time"
)

func requestedState(t *testing.T) State {
	t.Helper()
	s := New("item", "repo")
	s.AddRevision(Revision{Head: "head", Commit: "commit", Tree: "tree", Ref: "ref", Branch: "topic", Base: "base"})
	_, err := s.Apply(Mutation{Kind: "intent", Intent: "request_review", Revision: "r1", Actor: "requester", Target: Target{Branch: "main", RepositoryID: "repo"}, Message: "squash", Rebase: true}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRequestNeedsRevisionRequesterAndResolvedTarget(t *testing.T) {
	for _, mutation := range []Mutation{
		{Kind: "intent", Intent: "request_review", Actor: "requester", Target: Target{Branch: "main", RepositoryID: "repo"}},
		{Kind: "intent", Intent: "request_review", Revision: "r1", Target: Target{Branch: "main", RepositoryID: "repo"}},
		{Kind: "intent", Intent: "request_review", Revision: "r1", Actor: "requester"},
		{Kind: "intent", Intent: "request_review", Revision: "r1", Actor: "requester", Target: Target{Branch: "main", RepositoryID: "other"}},
	} {
		s := New("item", "repo")
		s.AddRevision(Revision{Head: "head"})
		if _, err := s.Apply(mutation, time.Now()); err == nil {
			t.Fatalf("accepted incomplete request: %+v", mutation)
		}
		if len(s.Approvals) != 0 {
			t.Fatal("failed request mutated history")
		}
	}
}

func TestMergeConsumesOnlyMatchingRequestAndRecordsApproval(t *testing.T) {
	for _, mismatch := range []string{"revision", "target", ""} {
		t.Run(mismatch, func(t *testing.T) {
			s := requestedState(t)
			m := Merge{Revision: "r1", Target: "refs/heads/main", Actor: "merger", NotWhatWasReviewed: true, CreatedAt: time.Now().UTC()}
			if mismatch == "revision" {
				m.Revision = "r2"
			}
			if mismatch == "target" {
				m.Target = "other"
			}
			consumed := s.RecordMerge(m)
			if consumed != (mismatch == "") {
				t.Fatal("wrong request consumed", s)
			}
			if mismatch != "" {
				if s.OutstandingRequest() == nil || len(s.Approvals) != 1 {
					t.Fatal("unrelated merge changed request")
				}
				return
			}
			if s.OutstandingRequest() != nil || !s.Approved("r1") {
				t.Fatal("request not consumed/approved", s)
			}
			approval := s.Approvals[len(s.Approvals)-1]
			if approval.Actor != "merger" || approval.Revision != "r1" || s.Merges[0].RequestID != "a1" || !s.Merges[0].NotWhatWasReviewed {
				t.Fatal("merge evidence missing", s)
			}
			// Persisted intent history must retain consumption, actor and patch result.
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			var restored State
			if err := json.Unmarshal(b, &restored); err != nil {
				t.Fatal(err)
			}
			if err := restored.Validate("item", "repo"); err != nil {
				t.Fatal(err)
			}
			if restored.OutstandingRequest() != nil || restored.Merges[0].Actor != "merger" {
				t.Fatal("consumption lost after restore")
			}
		})
	}
}

func TestManagerWithdrawsRequestWithoutImpersonatingRequester(t *testing.T) {
	s := requestedState(t)
	if _, err := s.Apply(Mutation{Kind: "intent", Intent: "withdraw_request", Actor: "manager", ManageRequest: true}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if s.OutstandingRequest() != nil || s.Approvals[len(s.Approvals)-1].Actor != "manager" {
		t.Fatalf("withdrawal: %+v", s.Approvals)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var restored State
	if err := json.Unmarshal(b, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.OutstandingRequest() != nil {
		t.Fatal("withdrawn request reappeared after reload")
	}
}

func TestRequestWithdrawalIdentityAndConflictPersistence(t *testing.T) {
	s := requestedState(t)
	s.OutstandingRequest().Conflicting = true
	if !s.Approvals[0].Conflicting {
		t.Fatal("conflict update did not reach canonical state")
	}
	if _, err := s.Apply(Mutation{Kind: "intent", Intent: "withdraw_request", Actor: "other"}, time.Now()); err == nil {
		t.Fatal("other actor withdrew request")
	}
	if _, err := s.Apply(Mutation{Kind: "intent", Intent: "withdraw_request", Actor: "requester", Revision: "r2"}, time.Now()); err == nil {
		t.Fatal("withdrew other revision")
	}
	if _, err := s.Apply(Mutation{Kind: "intent", Intent: "withdraw_request", Actor: "requester"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if s.OutstandingRequest() != nil {
		t.Fatal("withdrawn request outstanding")
	}
}
