package review

import "testing"

func TestExcludedReviewersNeitherApproveNorBlock(t *testing.T) {
	s := State{Approvals: []Approval{{Actor: "item:child", Revision: "r1", Kind: "approve"}}}
	requirements := []Requirement{{ExcludedReviewers: []string{"item:child"}}}
	if got := s.Unmet("r1", requirements); len(got) != 1 || got[0] != "an approval" {
		t.Fatalf("excluded approval counted: %v", got)
	}
	s.Approvals = append(s.Approvals, Approval{Actor: "item:child", Revision: "r1", Kind: "request_changes"}, Approval{Actor: "user:operator", Revision: "r1", Kind: "approve"})
	if got := s.Unmet("r1", requirements); len(got) != 0 {
		t.Fatalf("excluded changes blocked: %v", got)
	}
	requirements[0].Reviewers = []string{"item:child"}
	if got := s.Unmet("r1", requirements); len(got) != 1 || got[0] != "an approval by item:child" {
		t.Fatalf("explicit excluded reviewer counted: %v", got)
	}
}
