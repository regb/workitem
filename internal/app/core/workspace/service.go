package workspace

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
)

type Store interface {
	SaveManifest(context.Context, model.Manifest) error
	AppendEvent(context.Context, string, model.Event) error
	LoadAgentRuntime(string) (*model.AgentRuntime, error)
	ListManifests() ([]model.Manifest, []error)
	WorktreesDir() string
}

type Git interface {
	Head(context.Context, string) (string, error)
	StatusPorcelain(context.Context, string) (string, error)
	CurrentBranch(context.Context, string) (string, error)
	BranchExists(context.Context, string, string) (bool, error)
	WorktreeAdd(context.Context, model.WorktreeAddOptions) error
	Switch(context.Context, string, string, string, bool) error
	CommitAll(context.Context, string, string) (string, error)
}

type Tmux interface {
	HasSession(context.Context, string) (bool, error)
}

type PrepareCheckout func(context.Context, contract.CheckoutPreparation) ([]string, error)

type Resolver func(context.Context, contract.ResolveOptions) (model.Manifest, error)
type OwnershipObserver func(*model.AgentRuntime) bool

type Service struct {
	store     Store
	git       Git
	tmux      Tmux
	prepare   PrepareCheckout
	resolve   Resolver
	ownership OwnershipObserver
	now       func() time.Time
}

func New(st Store, git Git, tmux Tmux, prepare PrepareCheckout, resolve Resolver, ownership OwnershipObserver, now func() time.Time) *Service {
	return &Service{store: st, git: git, tmux: tmux, prepare: prepare, resolve: resolve, ownership: ownership, now: now}
}

type GitStatus struct {
	// Retain inspection failures for mutations, while read-only status still
	// reports them as warnings rather than failing the whole response.
	BranchError     error  `json:"-"`
	StatusError     error  `json:"-"`
	CurrentHead     string `json:"current_head"`
	ExpectedBranch  string `json:"expected_branch,omitempty"`
	CurrentBranch   string `json:"current_branch,omitempty"`
	BranchMatches   bool   `json:"branch_matches"`
	BranchMismatch  bool   `json:"branch_mismatch,omitempty"`
	Dirty           bool   `json:"dirty"`
	StatusPorcelain string `json:"status_porcelain"`
}
type StatusResult struct {
	WorkItemID string         `json:"work_item_id"`
	State      string         `json:"state"`
	Checkout   model.Checkout `json:"checkout"`
	Git        GitStatus      `json:"git"`
	Manifest   model.Manifest `json:"manifest"`
	Warnings   []string       `json:"warnings"`
}

func ExpectedBranch(m model.Manifest) string {
	return strings.TrimSpace(m.Checkout.Specification.Branch)
}

func (s *Service) Status(ctx context.Context, opts contract.ResolveOptions) (StatusResult, error) {
	m, e := s.resolve(ctx, opts)
	if e != nil {
		return StatusResult{}, e
	}
	return inspectStatus(ctx, s.git, m)
}

func inspectStatus(ctx context.Context, git Git, m model.Manifest) (StatusResult, error) {
	res := StatusResult{WorkItemID: m.ID, State: m.State, Checkout: m.Checkout, Manifest: m, Warnings: []string{}}
	res.Git.ExpectedBranch = ExpectedBranch(m)
	if !m.Checkout.Present() || m.Checkout.Claim == nil || m.Checkout.Claim.Path == "" {
		res.Warnings = append(res.Warnings, "checkout is absent")
		return res, nil
	}
	if _, e := os.Stat(m.Checkout.Claim.Path); e != nil {
		// Mutations previously called Git directly. Preserve that error even
		// when the read-only status view can only report an unavailable path.
		_, res.Git.BranchError = git.CurrentBranch(ctx, m.Checkout.Claim.Path)
		res.Warnings = append(res.Warnings, "checkout path is unavailable: "+e.Error())
		return res, nil
	}
	if b, e := git.CurrentBranch(ctx, m.Checkout.Claim.Path); e == nil {
		res.Git.CurrentBranch = b
		res.Git.BranchMatches = res.Git.ExpectedBranch != "" && b == res.Git.ExpectedBranch
		res.Git.BranchMismatch = res.Git.ExpectedBranch != "" && b != res.Git.ExpectedBranch
	} else {
		res.Git.BranchError = e
		res.Warnings = append(res.Warnings, "could not inspect checkout branch: "+e.Error())
	}
	if h, e := git.Head(ctx, m.Checkout.Claim.Path); e == nil {
		res.Git.CurrentHead = h
	} else {
		res.Warnings = append(res.Warnings, "could not resolve checkout HEAD: "+e.Error())
	}
	if x, e := git.StatusPorcelain(ctx, m.Checkout.Claim.Path); e == nil {
		res.Git.StatusPorcelain = x
		res.Git.Dirty = strings.TrimSpace(x) != ""
	} else {
		res.Git.StatusError = e
		res.Warnings = append(res.Warnings, "could not inspect checkout status: "+e.Error())
	}
	return res, nil
}
