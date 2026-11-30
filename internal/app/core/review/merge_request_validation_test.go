package review

import "testing"

func TestLegacyIntentIsNotMergeConsentAndMalformedRequestRejected(t *testing.T) {
	s := requestedState(t)
	legacy := s.Approvals[0]
	legacy.Target = Target{}
	legacy.Actor = ""
	legacy.Rebase = false
	s.Approvals = []Approval{legacy}
	if err := s.Validate("item", "repo"); err != nil {
		t.Fatal("historical review intent rejected", err)
	}
	if s.OutstandingRequest() != nil {
		t.Fatal("historical targetless intent granted merge consent")
	}
	for _, a := range []Approval{
		{Actor: "requester"},
		{Target: Target{Branch: "main", RepositoryID: "repo"}},
		{Actor: "requester", Target: Target{Branch: "main", RepositoryID: "wrong"}},
		{Actor: "requester", Target: Target{Branch: "\x00", RepositoryID: "repo"}},
	} {
		a.Kind = "request_review"
		a.Revision = "r1"
		s.Approvals = []Approval{a}
		if err := s.Validate("item", "repo"); err == nil {
			t.Fatalf("malformed request persisted: %+v", a)
		}
	}
}
