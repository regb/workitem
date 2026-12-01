package review

import (
	"reflect"
	"testing"
)

func TestUnmetCountsEachReviewersLatestVerdictOnTheRevision(t *testing.T) {
	s := State{Approvals: []Approval{
		{Actor: "item:a", Revision: "r1", Kind: "approve"},
		{Actor: "item:b", Revision: "r1", Kind: "request_changes"},
		{Actor: "item:c", Revision: "r2", Kind: "approve"},
		{Actor: "item:d", Revision: "r2", Kind: "request_changes"},
		{Actor: "item:d", Revision: "r2", Kind: "approve"},
		{Actor: "item:e", Revision: "r3", Kind: "approve"},
		{Actor: "item:e", Revision: "r3", Kind: "withdraw_approval"},
		{Actor: "item:f", Revision: "r3", Kind: "request_review"},
	}}
	any := []Requirement{{}}
	for _, tt := range []struct {
		revision     string
		requirements []Requirement
		want         []string
	}{
		{"r1", any, []string{"changes requested by item:b"}},
		{"r2", any, nil},
		{"r2", []Requirement{{Reviewers: []string{"item:c", "item:d"}}}, nil},
		{"r2", []Requirement{{Reviewers: []string{"item:a"}}}, []string{"an approval by item:a"}},
		{"r3", any, []string{"an approval"}},
		{"r4", any, []string{"an approval"}},
		{"r1", nil, []string{"changes requested by item:b"}},
	} {
		if got := s.Unmet(tt.revision, tt.requirements); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s %v: got %q, want %q", tt.revision, tt.requirements, got, tt.want)
		}
	}
}
