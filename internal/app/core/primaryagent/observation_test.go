package primaryagent

import (
	"context"
	"errors"
	"testing"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
)

type branchObservationGit struct {
	branch, head, dirty string
	err                 error
}

func (g branchObservationGit) Head(context.Context, string) (string, error) { return g.head, g.err }
func (g branchObservationGit) CurrentBranch(context.Context, string) (string, error) {
	return g.branch, g.err
}
func (g branchObservationGit) StatusPorcelain(context.Context, string) (string, error) {
	return g.dirty, g.err
}

func TestWorktreeBranchPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, kind, branch, head, dirty, status string
		mismatch                                bool
		err                                     error
	}{
		{name: "managed clean", kind: model.WorkspaceKindManagedSlot, branch: "master", head: "base", status: "clean"},
		{name: "managed dirty", kind: model.WorkspaceKindManagedSlot, branch: "master", head: "base", dirty: " M file", status: "changed"},
		{name: "managed divergence", kind: model.WorkspaceKindManagedSlot, branch: "experiment", head: "base", status: "changed", mismatch: true},
		{name: "managed detached", kind: model.WorkspaceKindManagedSlot, head: "base", status: "changed", mismatch: true},
		{name: "inspection failure", kind: model.WorkspaceKindManagedSlot, status: "problem", mismatch: true, err: errors.New("git failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir()
			m := model.Manifest{Repository: model.Repository{CreatedFromCommit: "base"}, Checkout: model.Checkout{Specification: model.CheckoutSpecification{Kind: tc.kind, Branch: "master"}, ClaimGeneration: 1, Claim: &model.WorkspaceClaim{ID: "test-claim", Generation: 1, Executor: model.ExecutorLocal, Path: path}}}
			s := New(nil, nil, branchObservationGit{tc.branch, tc.head, tc.dirty, tc.err}, nil, nil, nil, nil, nil)
			s.CheckoutPath = func(model.Manifest) string { return path }
			s.CheckoutSnapshot = func(context.Context, model.Manifest) (contract.WorktreeSnapshot, error) {
				result := contract.WorktreeSnapshot{Path: path, Branch: tc.branch, Head: tc.head, Porcelain: tc.dirty}
				if tc.err != nil {
					result.InspectionProblem = true
					result.Warnings = []string{"could not inspect checkout: " + tc.err.Error()}
				}
				return result, nil
			}
			got, warnings := s.inspectWorktree(context.Background(), m)
			if got.Status != tc.status || got.BranchMismatch != tc.mismatch || got.CurrentBranch != tc.branch {
				t.Fatalf("status=%+v warnings=%v", got, warnings)
			}
			if tc.err == nil && !tc.mismatch && len(warnings) != 0 {
				t.Fatalf("warnings=%v", warnings)
			}
		})
	}
}
