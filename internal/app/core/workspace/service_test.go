package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
)

type fakeGit struct{}

func (fakeGit) Head(context.Context, string) (string, error)                { return "abc", nil }
func (fakeGit) StatusPorcelain(context.Context, string) (string, error)     { return " M file", nil }
func (fakeGit) CurrentBranch(context.Context, string) (string, error)       { return "wi/item-1", nil }
func (fakeGit) BranchExists(context.Context, string, string) (bool, error)  { return false, nil }
func (fakeGit) WorktreeAdd(context.Context, model.WorktreeAddOptions) error { return nil }
func (fakeGit) Switch(context.Context, string, string, string, bool) error  { return nil }
func (fakeGit) CommitAll(context.Context, string, string) (string, error)   { return "", nil }
func (fakeGit) CommitAllExcept(context.Context, string, string, []string) (string, error) {
	return "", nil
}

func (fakeGit) RemoveWorktree(_ context.Context, _, path string) error {
	return os.RemoveAll(path)
}
func (fakeGit) PruneWorktrees(context.Context, string) error { return nil }
func (fakeGit) CleanCheckout(context.Context, string, []string) ([]string, error) {
	return nil, nil
}

type recordingStore struct {
	saved  model.Manifest
	events []model.Event
}

func (s *recordingStore) SaveManifest(_ context.Context, m model.Manifest) error {
	s.saved = m
	return nil
}
func (s *recordingStore) AppendEvent(_ context.Context, _ string, event model.Event) error {
	s.events = append(s.events, event)
	return nil
}
func (*recordingStore) LoadAgentRuntime(string) (*model.AgentRuntime, error) { return nil, nil }
func (*recordingStore) ListManifests() ([]model.Manifest, []error)           { return nil, nil }
func (*recordingStore) WorktreesDir() string                                 { return "" }
func (*recordingStore) RepositoryFilesDir(string) string                     { return "" }

func TestCheckoutPreparationCanStopClaimPublication(t *testing.T) {
	called := false
	s := New(nil, fakeGit{}, nil, func(ctx context.Context, r contract.CheckoutPreparation) ([]string, error) {
		called = true
		if !r.Reused || r.Generation != 4 {
			t.Fatal(r)
		}
		return nil, fmt.Errorf("preparation failed")
	}, nil, nil, nil)
	m := model.Manifest{Checkout: model.Checkout{ClaimGeneration: 3}}
	result, err := s.hostPool().finishSlotAssignment(context.Background(), m, "/slot", "branch", "source", nil, true)
	if err == nil || !called || result.Manifest.Checkout.Claim != nil {
		t.Fatalf("result=%+v error=%v", result, err)
	}
}

func TestStatus(t *testing.T) {
	claimed := func(path string) model.Checkout {
		return model.Checkout{Specification: model.CheckoutSpecification{Branch: "wi/item-1"}, ClaimGeneration: 1, Claim: &model.WorkspaceClaim{ID: "test-claim", Generation: 1, Executor: model.ExecutorLocal, Path: path}}
	}
	present := t.TempDir()
	tests := []struct {
		name     string
		state    string
		checkout model.Checkout
		check    func(t *testing.T, res StatusResult)
	}{
		{"absent", model.StateBacklog, model.Checkout{Specification: model.CheckoutSpecification{Branch: "wi/item-1"}}, func(t *testing.T, res StatusResult) {
			if len(res.Warnings) != 1 || res.Warnings[0] != "checkout is absent" || res.Git.ExpectedBranch != "wi/item-1" {
				t.Fatalf("result=%+v", res)
			}
		}},
		{"unavailable", model.StateActive, claimed(filepath.Join(t.TempDir(), "missing")), func(t *testing.T, res StatusResult) {
			if len(res.Warnings) != 1 || res.Git.CurrentHead != "" {
				t.Fatalf("result=%+v", res)
			}
		}},
		{"present", model.StateActive, claimed(present), func(t *testing.T, res StatusResult) {
			if !res.Git.BranchMatches || !res.Git.Dirty || res.Git.CurrentHead != "abc" {
				t.Fatalf("result=%+v", res)
			}
			if _, err := os.Stat(present); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resolve := func(context.Context, contract.ResolveOptions) (model.Manifest, error) {
				return model.Manifest{ID: "item-1", State: tc.state, Checkout: tc.checkout}, nil
			}
			res, err := New(nil, fakeGit{}, nil, nil, resolve, nil, nil).Status(context.Background(), contract.ResolveOptions{})
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, res)
		})
	}
}
