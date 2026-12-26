package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/regb/workitem/internal/apperr"
	"strings"
	"time"
)

const (
	DescriptionFilename = "DESCRIPTION.md"

	// Lifecycle states describe resource ownership only. Whether an active
	// item can make progress is expressed by blockers, and how it ended by a
	// resolution recorded when it closes.
	StateBacklog = "backlog"
	StateActive  = "active"
	StateClosed  = "closed"

	CheckoutPresent = "present"
	CheckoutAbsent  = "absent"

	WorkspaceKindManagedSlot = "managed-slot"
	// LegacyWorkspaceKindRepositoryHome is used only by offline migration tools.
	LegacyWorkspaceKindRepositoryHome = "repository-home"

	ExecutorLocal = "local"
)

type Manifest struct {
	ID             string    `json:"id"`
	Slug           string    `json:"slug"`
	Title          string    `json:"title"`
	State          string    `json:"state"`
	StateChangedAt time.Time `json:"state_changed_at"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`

	Repository          Repository    `json:"repository"`
	Checkout            Checkout      `json:"checkout"`
	PrimaryConversation *Conversation `json:"primary_conversation,omitempty"`
	Agent               string        `json:"agent,omitempty"`
	// AgentSettings override the agent profile's driver configuration for
	// this item, such as its model or thinking level. Every runtime that
	// starts or resumes the conversation uses them.
	AgentSettings map[string]string `json:"agent_settings,omitempty"`
	Labels        []string          `json:"labels"`
	DeepWork      bool              `json:"deep_work"`
	Priority      int32             `json:"priority,omitempty"`
	Pinned        bool              `json:"pinned,omitempty"`
	SnoozedUntil  *time.Time        `json:"snoozed_until,omitempty"`
	Resolution    string            `json:"resolution,omitempty"`
	// ClosedSlug is the slug a closed item had, so that it still names the
	// item; a new active item with that slug takes precedence.
	ClosedSlug string    `json:"closed_slug,omitempty"`
	Blockers   []Blocker `json:"blockers,omitempty"`
	// FollowUps are messages from cleared blockers, waiting to be sent to the
	// agent once the item no longer waits.
	FollowUps []FollowUp `json:"follow_ups,omitempty"`
	// Owner is who the item is for: a user, or the item whose agent created
	// it to delegate work. Empty is the operator, as for items created
	// before owners were recorded.
	Owner string `json:"owner,omitempty"`
	// Upstream is merge intent, independent of ownership and provenance.
	Upstream *ItemUpstream `json:"upstream,omitempty"`
	// About records the target and immutable review revision selected at creation.
	// It is absent on ordinary items and items created before it was recorded.
	About        *ItemAbout          `json:"about,omitempty"`
	RenderRecord *PromptRenderRecord `json:"render_record,omitempty"`
	// Environment names the repository environment the item's processes
	// get over the repository's default, empty for none; EnvironmentChosenBy
	// is the principal that gave it the item.
	Environment         string `json:"environment,omitempty"`
	EnvironmentChosenBy string `json:"environment_chosen_by,omitempty"`
}

// ItemAbout records what an item was created about. Revision is empty when
// creation used the target head rather than a captured review revision.
type ItemAbout struct {
	ItemID   string `json:"item_id"`
	Revision string `json:"revision,omitempty"`
}

// OwnerPrincipal is the item's owner, the operator when none is recorded.
func (m Manifest) OwnerPrincipal() string {
	if m.Owner == "" {
		return OperatorUser
	}
	return m.Owner
}

// OwnerChain walks an item's owners: the items that own it, nearest first,
// ending with the first one a person owns. lookup finds an item by ID; a
// missing or cyclic chain ends where it breaks.
func OwnerChain(m Manifest, lookup func(string) (Manifest, bool)) []Manifest {
	chain := []Manifest{}
	seen := map[string]bool{m.ID: true}
	for current := m; current.Delegated(); {
		owner, ok := lookup(PrincipalItem(current.Owner))
		if !ok || seen[owner.ID] || len(chain) >= 32 {
			break
		}
		seen[owner.ID] = true
		chain = append(chain, owner)
		current = owner
	}
	return chain
}

// Delegated reports an item another item owns.
func (m Manifest) Delegated() bool { return PrincipalItem(m.Owner) != "" }

func (m Manifest) TerminalSessionName() string {
	return TerminalSessionName(m.ID)
}

type Repository struct {
	ID                string `json:"id,omitempty"`
	Name              string `json:"-"`
	IntegrationBranch string `json:"-"`
	RootAtCreation    string `json:"root_at_creation"`
	GitCommonDir      string `json:"git_common_dir"`
	RemoteURL         string `json:"remote_url"`
	CreatedFromCommit string `json:"created_from_commit"`
	CurrentRoot       string `json:"current_root,omitempty"`
}

// MarshalJSON persists only repository identity and immutable item provenance for
// registered repositories. Operational fields are resolved, never copied intent.
func (r Repository) MarshalJSON() ([]byte, error) {
	if r.ID != "" {
		return json.Marshal(struct {
			ID     string `json:"id"`
			Commit string `json:"created_from_commit"`
		}{r.ID, r.CreatedFromCommit})
	}
	type legacy Repository
	return json.Marshal(legacy(r))
}

func (r *Repository) UnmarshalJSON(data []byte) error {
	type decoded Repository
	var value decoded
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value.ID != "" {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			return err
		}
		for _, key := range []string{"root_at_creation", "git_common_dir", "remote_url", "current_root"} {
			if _, ok := fields[key]; ok {
				return fmt.Errorf("registered repository references must not contain %s", key)
			}
		}
	}
	*r = Repository(value)
	return nil
}

// OperationalRoot returns the resolved Git location used for operations. For
// registered repositories this is the owned bare store; immutable provenance is
// the repository ID and CreatedFromCommit, not the hydrated filesystem paths.
func (r Repository) OperationalRoot() string {
	if root := strings.TrimSpace(r.CurrentRoot); root != "" {
		return root
	}
	return strings.TrimSpace(r.RootAtCreation)
}

func RepositoryKey(repository Repository) string {
	if repository.ID != "" {
		return repository.ID
	}
	value := strings.TrimSpace(repository.GitCommonDir)
	if value == "" {
		value = strings.TrimSpace(repository.RemoteURL)
	}
	if value == "" {
		value = strings.TrimSpace(repository.RootAtCreation)
	}
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:8])
}

type Checkout struct {
	Specification   CheckoutSpecification `json:"specification"`
	ClaimGeneration uint64                `json:"claim_generation"`
	Claim           *WorkspaceClaim       `json:"claim"`
	// MovedWork is the commit that holds the uncommitted changes of an item
	// moving to another placement, until its next checkout has them.
	MovedWork string `json:"moved_work,omitempty"`
}

type CheckoutSpecification struct {
	Kind     string `json:"kind"`
	Executor string `json:"executor"`
	Branch   string `json:"branch"`
	// FreshSlot: the item never takes a warm slot another item released,
	// and its slot is destroyed when released instead of kept warm.
	FreshSlot bool `json:"fresh_slot,omitempty"`
}

type WorkspaceClaim struct {
	Placement     *Placement `json:"placement,omitempty"`
	HostPath      string     `json:"host_path,omitempty"`
	ID            string     `json:"id"`
	Generation    uint64     `json:"generation"`
	Executor      string     `json:"executor"`
	RepositoryKey string     `json:"repository_key,omitempty"`
	Slot          string     `json:"slot,omitempty"`
	Path          string     `json:"path"`
	// Reuse says what claiming a warm slot removed from it. It is absent
	// for a new slot.
	Reuse *SlotReuse `json:"reuse,omitempty"`
}

// SlotReuse is what cleaning a warm slot for a new claim did: the untracked
// paths of its checkout it removed (the first MaxReportedRemovals of them;
// RemovedCount counts them all) and the keep paths it spared.
type SlotReuse struct {
	Removed      []string `json:"removed,omitempty"`
	RemovedCount int      `json:"removed_count,omitempty"`
	Kept         []string `json:"kept,omitempty"`
}

// MaxReportedRemovals bounds the removed paths a claim records.
const MaxReportedRemovals = 50

// NewSlotReuse records a cleaning that removed removed and spared keep.
func NewSlotReuse(removed, keep []string) *SlotReuse {
	r := &SlotReuse{RemovedCount: len(removed), Kept: append([]string(nil), keep...)}
	r.Removed = append([]string(nil), removed[:min(len(removed), MaxReportedRemovals)]...)
	return r
}

// Summary says what the cleaning removed, for logs and warnings; empty when
// it removed nothing.
func (r *SlotReuse) Summary(slot string) string {
	if r == nil || r.RemovedCount == 0 {
		return ""
	}
	listed := strings.Join(r.Removed, ", ")
	if more := r.RemovedCount - len(r.Removed); more > 0 {
		listed += fmt.Sprintf(" and %d more", more)
	}
	kept := "nothing was kept: list paths to keep under [workspace] keep in the repository's .config/wi.toml"
	if len(r.Kept) > 0 {
		kept = "kept " + strings.Join(r.Kept, ", ")
	}
	return fmt.Sprintf("reused slot %s: removed untracked %s; %s", slot, listed, kept)
}

// UnmarshalJSON rejects obsolete flat records rather than silently dropping
// checkout intent. Local data conversion is an offline, one-time operation.
func (c *Checkout) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if spec, ok := fields["specification"]; !ok || string(spec) == "null" {
		return fmt.Errorf("checkout specification is required")
	}
	for _, key := range []string{"kind", "branch", "path", "executor"} {
		if _, ok := fields[key]; ok {
			return fmt.Errorf("obsolete flat checkout field %q", key)
		}
	}
	type current Checkout
	var decoded current
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*c = Checkout(decoded)
	return nil
}

func NewCheckout(kind, executor, branch string) Checkout {
	return Checkout{Specification: CheckoutSpecification{Kind: kind, Executor: executor, Branch: branch}}
}

func (c *Checkout) AssignNewClaim(executor, repositoryKey, slot, path string) (*WorkspaceClaim, error) {
	if c.Claim != nil {
		return nil, fmt.Errorf("workspace already has claim %s", c.Claim.ID)
	}
	if c.ClaimGeneration == ^uint64(0) {
		return nil, apperr.Exhaustedf("workspace claim generation exhausted")
	}
	id, err := NewID()
	if err != nil {
		return nil, err
	}
	claim := &WorkspaceClaim{ID: id, Generation: c.ClaimGeneration + 1, Executor: executor, RepositoryKey: repositoryKey, Slot: slot, Path: path}
	c.ClaimGeneration = claim.Generation
	c.Claim = claim
	return claim, nil
}

func (c *Checkout) AcceptClaim(claim WorkspaceClaim) error {
	if c.Claim != nil {
		return fmt.Errorf("workspace already has claim %s", c.Claim.ID)
	}
	if claim.Generation == 0 || claim.Generation != c.ClaimGeneration+1 {
		return apperr.Stalef("workspace claim generation %d does not follow %d", claim.Generation, c.ClaimGeneration)
	}
	c.ClaimGeneration = claim.Generation
	c.Claim = &claim
	return nil
}

func (c Checkout) EverMaterialized() bool { return c.ClaimGeneration > 0 }

func (c Checkout) Present() bool {
	return c.Claim != nil && strings.TrimSpace(c.Claim.Path) != ""
}

func (c Checkout) Presence() string {
	if c.Present() {
		return CheckoutPresent
	}
	return CheckoutAbsent
}

func (c *Checkout) ClearClaim() {
	c.Claim = nil
}

type Conversation struct {
	Driver   string `json:"driver,omitempty"`
	Executor string `json:"executor,omitempty"`
	ID       string `json:"id"`
	Locator  string `json:"locator,omitempty"`
	Format   string `json:"format,omitempty"`
}

func (c Conversation) NativeLocator() string { return c.Locator }

// NewManifest returns a manifest populated with stable defaults.
func NewManifest(id, slug, title string, labels []string, deepWork bool, now time.Time, repo Repository, checkout Checkout) Manifest {
	if checkout.Specification.Kind == "" {
		checkout.Specification.Kind = WorkspaceKindManagedSlot
	}
	if checkout.Specification.Executor == "" {
		checkout.Specification.Executor = ExecutorLocal
	}
	if strings.TrimSpace(checkout.Specification.Branch) == "" {
		checkout.Specification.Branch = ItemBranchName(slug, id)
	}
	normalizedLabels, err := NormalizeLabels(labels)
	if err != nil {
		normalizedLabels = []string{}
	}
	return Manifest{
		ID:                  id,
		Slug:                slug,
		Title:               title,
		State:               StateBacklog,
		StateChangedAt:      now,
		CreatedAt:           now,
		UpdatedAt:           now,
		Repository:          repo,
		Checkout:            checkout,
		PrimaryConversation: nil,
		Agent:               "default",
		Labels:              normalizedLabels,
		DeepWork:            deepWork,
	}
}
