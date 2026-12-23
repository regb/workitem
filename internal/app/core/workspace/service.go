package workspace

import (
	"context"
	"fmt"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"strings"
	"time"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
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
	CommitAllExcept(context.Context, string, string, []string) (string, error)
	// CleanCheckout resets a checkout to its HEAD and removes what Git
	// does not track but the keep paths; it returns what it removed.
	CleanCheckout(context.Context, string, []string) ([]string, error)
	// RemoveWorktree removes a worktree of the repository, with its
	// untracked and ignored files, and prunes the repository's records.
	RemoveWorktree(ctx context.Context, repoRoot, path string) error
	// PruneWorktrees drops records of worktrees whose directories are gone.
	PruneWorktrees(ctx context.Context, repoRoot string) error
}

type Tmux interface {
	HasSession(context.Context, string) (bool, error)
}

type PrepareCheckout func(context.Context, contract.CheckoutPreparation) ([]string, error)

type Resolver func(context.Context, contract.ResolveOptions) (model.Manifest, error)
type OwnershipObserver func(*model.AgentRuntime) bool

type Service struct {
	registry              *placement.Registry
	loadPlacementProfiles func(context.Context) (model.PlacementProfiles, error)
	store                 Store
	git                   Git
	tmux                  Tmux
	prepare               PrepareCheckout
	resolve               Resolver
	ownership             OwnershipObserver
	now                   func() time.Time
	clone                 CloneOptions
	slotMounts            SlotMounts
	keepPaths             KeepPaths
	slotEnvironment       SlotEnvironment
	diskNote              DiskNote
	endLeftovers          EndLeftovers
	slotLost              func(context.Context, model.Manifest, SlotLost)
}

// KeepPaths returns the checkout paths a repository keeps when a warm slot
// is cleaned for an item of it: its checked-in list, validated.
type KeepPaths func(ctx context.Context, m model.Manifest) ([]string, error)

// EndLeftovers ends the processes on this host that belong to a released
// workspace claim, and returns warnings that name them.
type EndLeftovers func(ctx context.Context, claimID string) []string

// WithEndLeftovers supplies what ends a released worktree's processes.
func (s *Service) WithEndLeftovers(end EndLeftovers) *Service { s.endLeftovers = end; return s }

// WithKeepPaths supplies the keep lists of repositories.
func (s *Service) WithKeepPaths(keep KeepPaths) *Service { s.keepPaths = keep; return s }

// keep reads the item's repository's keep list.
func (s *Service) keep(ctx context.Context, m model.Manifest) ([]string, error) {
	if s.keepPaths == nil {
		return nil, nil
	}
	keep, err := s.keepPaths(ctx, m)
	if err != nil {
		return nil, fmt.Errorf("read the repository's keep list: %w", err)
	}
	return keep, nil
}

// SlotMounts are the host directories an item's relayed slot mounts besides
// its checkout, such as its account's login directory.
type SlotMounts func(ctx context.Context, m model.Manifest) ([]slotprotocol.Mount, error)

// WithSlotMounts supplies the directories relayed slots mount.
func (s *Service) WithSlotMounts(mounts SlotMounts) *Service { s.slotMounts = mounts; return s }

// WithClone supplies what clone slots need.
func (s *Service) WithClone(o CloneOptions) *Service { s.clone = o; return s }

func New(st Store, git Git, tmux Tmux, prepare PrepareCheckout, resolve Resolver, ownership OwnershipObserver, now func() time.Time) *Service {
	return &Service{store: st, git: git, tmux: tmux, prepare: prepare, resolve: resolve, ownership: ownership, now: now}
}

func (s *Service) WithPlacementProfiles(load func(context.Context) (model.PlacementProfiles, error)) *Service {
	s.loadPlacementProfiles = load
	return s
}

func (s *Service) WithPlacementRegistry(r *placement.Registry) *Service { s.registry = r; return s }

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
