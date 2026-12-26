package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/diskspace"
	"strconv"
	"strings"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agent"
	agentdriver "github.com/regb/workitem/internal/agentdriver"
	terminaladapter "github.com/regb/workitem/internal/app/adapter/tmux/terminal"
	"github.com/regb/workitem/internal/app/contract"
	attentioncore "github.com/regb/workitem/internal/app/core/attention"
	itemcore "github.com/regb/workitem/internal/app/core/item"
	agentcore "github.com/regb/workitem/internal/app/core/primaryagent"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	viewapp "github.com/regb/workitem/internal/app/view"
	"github.com/regb/workitem/internal/config"
	"github.com/regb/workitem/internal/coordinator"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/leftovers"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	"github.com/regb/workitem/internal/plugin"
	processpkg "github.com/regb/workitem/internal/process"
	"github.com/regb/workitem/internal/secrets"
	"github.com/regb/workitem/internal/store"
	tmuxpkg "github.com/regb/workitem/internal/tmux"
)

type Git interface {
	DetectRepository(ctx context.Context, dir, revision string) (model.RepositoryInfo, error)
	DefaultBranch(ctx context.Context, repoRoot string) (string, error)
	Head(ctx context.Context, dir string) (string, error)
	StatusPorcelain(ctx context.Context, dir string) (string, error)
	UntrackedFiles(ctx context.Context, dir string) ([]string, error)
	ListFiles(ctx context.Context, dir string) ([]string, error)
	CurrentBranch(ctx context.Context, dir string) (string, error)
	BranchExists(ctx context.Context, repoRoot, branch string) (bool, error)
	WorktreeAdd(ctx context.Context, opts gitpkg.WorktreeAddOptions) error
	Switch(ctx context.Context, dir, branch, startPoint string, create bool) error
	CommitAll(ctx context.Context, dir, message string) (string, error)
	CommitAllExcept(context.Context, string, string, []string) (string, error)
	CleanCheckout(context.Context, string, []string) ([]string, error)
	RemoveWorktree(ctx context.Context, repoRoot, path string) error
	PruneWorktrees(ctx context.Context, repoRoot string) error
}

type Tmux interface {
	HasSession(ctx context.Context, name string) (bool, error)
	EnsureSession(ctx context.Context, spec tmuxpkg.SessionSpec) (bool, error)
	LaunchCommand(ctx context.Context, spec tmuxpkg.LaunchSpec) error
	PaneInfo(ctx context.Context, target string) (tmuxpkg.PaneInfo, error)
	KillSession(ctx context.Context, name string) error
	CurrentSession(ctx context.Context) (string, error)
	SessionEnvironment(ctx context.Context, name string) (map[string]string, error)
	GlobalEnvironment(ctx context.Context) (map[string]string, error)
}

type ProcessInspector interface {
	Alive(pid int) bool
	Info(pid int) (model.ProcessInfo, error)
	TerminateGroup(rootPID int) error
	FindDescendant(rootPID int, needles []string) (processpkg.Info, bool, error)
}

type ConversationBackend interface {
	ValidateConfig(ctx context.Context, agent string, config json.RawMessage) error
	NewConversation(ctx context.Context, id, agent string, config json.RawMessage) (model.Conversation, error)
	ConversationCWD(ctx context.Context, path string) (string, error)
	ForkConversation(ctx context.Context, sourcePath, targetPath, targetCWD string) error
	ObserveConversation(ctx context.Context, conversation model.Conversation, path string, now time.Time) (driverprotocol.ConversationObservation, []string, error)
	// InvokeModel sends one prompt to the model the config names: a bare
	// model call, without tools, workspace or conversation.
	InvokeModel(ctx context.Context, agent string, config json.RawMessage, request driverprotocol.ModelInvokeRequest) (driverprotocol.ModelInvokeResult, error)
}

// TokenUsageStore is the token usage ledger.
type TokenUsageStore interface {
	// RecordModelUsage counts model calls outside any conversation, for an
	// item or, without one, for the installation. provider bills for the
	// driver's own login.
	RecordModelUsage(itemID, driver, provider string, records []driverprotocol.UsageRecord) error
	// ForkTokenUsage says an item's conversation was copied to another file,
	// whose copied history is not to be counted again.
	ForkTokenUsage(ctx context.Context, itemID, targetLocator string) error
}

type Store interface {
	Ensure() error
	SaveManifest(ctx context.Context, manifest model.Manifest) error
	LoadTerminalRuntime(id string) (*model.TerminalRuntime, error)
	SaveTerminalRuntime(ctx context.Context, id string, workspace model.TerminalRuntime) error
	RemoveTerminalRuntime(ctx context.Context, id string) error
	LoadAgentRuntime(id string) (*model.AgentRuntime, error)
	SaveAgentRuntime(ctx context.Context, id string, runtime model.AgentRuntime) error
	AppendEvent(ctx context.Context, id string, event model.Event) error
	RemoveItem(id string) error
	LockPath(id string) string
	LoadManifest(id string) (model.Manifest, error)
	ListManifests() ([]model.Manifest, []error)
	Resolve(selector string) (model.Manifest, error)
	ResolveActiveSlug(slug string) (model.Manifest, error)
	FindByWorktree(path string) (model.Manifest, error)
	ItemDir(id string) string
	WorktreesDir() string
	RepositoryFilesDir(id string) string
	RepositoriesWithFiles() []string
}

type AgentDriverRunner func(context.Context, string, []string, driverprotocol.LaunchRequest, []string, func(driverprotocol.Ready) error) error

type BundledDriverCommand struct {
	Path string
	Args []string
}

type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

type App struct {
	Store Store
	Git   Git
	// WorkspaceSlots overrides host slots, for other placements and tests.
	WorkspaceSlots    workspacecore.SlotProvider
	PlacementRegistry *placement.Registry
	// DiskSpace watches the host filesystems wi and its slot drivers write
	// to: a claim, release or slot operation that fails while one is
	// nearly full says so. Nil checks nothing.
	DiskSpace               *diskspace.Monitor
	LoadPlacementSources    func(context.Context) ([]model.PlacementSource, error)
	RememberPlacementSource func(context.Context, model.PlacementSource) error
	Tmux                    Tmux
	ConversationBackends    map[string]ConversationBackend
	Preparation             plugin.Pipeline
	Process                 ProcessInspector
	Clock                   Clock
	NewID                   func() (string, error)
	SelfPath                string
	// SlotNotice tells an item's agent about its clone slot: its branch moved
	// in the store, or its upstream was refreshed after a refusal.
	SlotNotice func(ctx context.Context, item, kind, text string)
	// Background runs work no request or job owns; the daemon closes it at
	// shutdown. Without it such work runs inline.
	Background *BackgroundTasks
	// Environment is the daemon's own environment, the base of an agent
	// runtime's outside tmux. When nil, the process environment is used.
	Environment      map[string]string
	Coordinator      *coordinator.Client
	DaemonSocketPath string
	// APISocketPath is the daemon's public API socket, the one socket of
	// the daemon an enclosing slot may reach.
	APISocketPath string
	// DataRoot is wi's data directory, which no isolating slot may reach.
	DataRoot string
	// Secrets are the values placement profiles name for agents' logins.
	Secrets               *secrets.Store
	AgentRuntimeStateRoot string
	// ItemCredentials keeps the hashes of agent runtimes' credentials; the
	// daemon binds it to its database.
	ItemCredentials            ItemCredentialStore
	AgentRuntimeSocketRoot     string
	AgentRuntimeReadyTimeout   time.Duration
	AgentRuntimeReadyInterval  time.Duration
	ArchiveRuntimeStopTimeout  time.Duration
	ShutdownRuntimeStopTimeout time.Duration
	DeepWorkConfig             config.DeepWorkConfig
	ItemConfig                 config.ItemConfig
	ListConfig                 config.ListConfig
	RepoConfig                 config.RepoConfig
	AgentConfig                config.AgentConfig
	// LoadAgentProfiles reads the daemon's agent profiles. Without it, as in
	// tests, the app uses StaticAgentProfiles.
	LoadPlacementProfiles func(context.Context) (model.PlacementProfiles, error)
	LoadAgentProfiles     func(context.Context) (model.AgentProfiles, error)
	StaticAgentProfiles   model.AgentProfiles
	// LoadAccounts reads the daemon's provider accounts. Without it, as in
	// tests, the app uses StaticAccounts.
	LoadAccounts          func(context.Context) (model.Accounts, error)
	StaticAccounts        model.Accounts
	DriversConfig         map[string]config.DriverDefinitionConfig
	BundledDriverCommands map[string]BundledDriverCommand
	AgentRuntimeLauncher  agent.Launcher
	RunAgentDriver        AgentDriverRunner
	ReviewRecords         ReviewRecordStore
	// TokenUsage counts the tokens the app's own calls use. Without it they
	// are not counted.
	TokenUsage                     TokenUsageStore
	ReviewCaptures                 *ReviewCaptureQueue
	ConversationProjectionObserver agentcore.ConversationObserver
	WorkListObserver               viewapp.Observe
	AttentionActivityReader        func(context.Context, string) (AttentionActivity, error)
	// RepositoryEnvironment reads a repository's environment variables.
	RepositoryEnvironment func(context.Context, string) ([]model.EnvVar, error)
	// NamedEnvironment reads one of a repository's named environments.
	NamedEnvironment func(ctx context.Context, repositoryID, name string) (model.RepositoryEnvironment, error)
	// Leases is the coordinator's controller lease table; nil disables
	// single-controller enforcement.
	Leases ControlLeases
	// Plugins is the common catalog/host for native and executable contributions.
	Plugins *plugin.Host
	// ControlOutcomes waits for a driver's verdict on a submitted command;
	// nil trusts the control socket's handoff acknowledgement.
	ControlOutcomes ControlOutcomes
	// runtimeModes caches each agent profile's runtime.modes answer.
	runtimeModes runtimeModesCache
	// modelCatalogs caches each agent profile's config.models answer.
	modelCatalogs catalogCache
}

func New(st Store, git Git) *App {
	cfg := config.Default()
	a := &App{Store: st, Git: git, Process: processpkg.New(), Clock: realClock{}, NewID: model.NewID, DeepWorkConfig: cfg.DeepWork, ItemConfig: cfg.Item, ListConfig: cfg.List, RepoConfig: cfg.Repo, AgentConfig: cfg.Agent, DriversConfig: cfg.Drivers, AgentRuntimeLauncher: agent.ExecLauncher{}, RunAgentDriver: agentdriver.Run, ConversationBackends: map[string]ConversationBackend{}, BundledDriverCommands: map[string]BundledDriverCommand{}}
	return a
}

type ResolveOptions = contract.ResolveOptions

func (a *App) ResolveItem(ctx context.Context, opts ResolveOptions) (model.Manifest, error) {
	selector := strings.TrimSpace(opts.Selector)
	if selector != "" {
		return a.Store.Resolve(selector)
	}
	if opts.Env != nil {
		if id := strings.TrimSpace(opts.Env["WI_ID"]); id != "" {
			return a.Store.Resolve(id)
		}
	}
	if inTmux(opts.Env) && a.Tmux != nil {
		if session, err := a.Tmux.CurrentSession(ctx); err == nil && strings.TrimSpace(session) != "" {
			if env, err := a.Tmux.SessionEnvironment(ctx, session); err == nil {
				if id := strings.TrimSpace(env["WI_ID"]); id != "" {
					return a.Store.Resolve(id)
				}
			}
		}
	}
	if opts.CWD != "" {
		if m, err := a.Store.FindByWorktree(opts.CWD); err == nil {
			return m, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return model.Manifest{}, err
		}
	}
	return model.Manifest{}, fmt.Errorf("no work item selected; pass an item ID, active slug, unique keyword, or set WI_ID")
}

// Area services are assembled on demand from the composition root's current ports.
func (a *App) itemService() *itemcore.Service {
	return itemcore.New(a.Store, a.Git, a.ResolveItem, a.now, func() (string, error) { return a.NewID() }, a.ItemConfig.Defaults.Labels, func(repositoryRoot string) ([]string, []string, error) {
		project, warnings, err := config.LoadProjectForRepository(repositoryRoot)
		return project.Item.Defaults.Labels, warnings, err
	})
}
func (a *App) workspaceService() *workspacecore.Service {
	return workspacecore.New(a.Store, a.Git, a.Tmux, a.Preparation.PrepareCheckout, a.ResolveItem, func(runtime *model.AgentRuntime) bool {
		return a.primaryAgentService().ObserveOwnership(runtime).ProcessAlive
	}, a.now).WithPlacementProfiles(a.LoadPlacementProfiles).WithPlacementRegistry(a.PlacementRegistry).WithClone(a.cloneOptions()).WithSlotMounts(a.SlotLoginMounts).WithKeepPaths(a.repositoryKeepPaths).WithSlotEnvironment(a.slotEnvironment).WithDiskNote(a.DiskSpace.Note).WithEndLeftovers(leftovers.End).WithSlotLost(a.slotWasLost)
}
func (a *App) primaryAgentService() *agentcore.Service {
	service := agentcore.New(a.Store, a.Process, a.Git, a.Tmux, a.ResolveItem, func() (string, error) { return a.NewID() }, a.now, func(ctx context.Context, itemID string) (bool, error) {
		status, err := a.AgentStatus(ctx, AgentStatusOptions{ResolveOptions: ResolveOptions{Selector: itemID}})
		return status.Status == "busy", err
	})
	service.Profile = func(m model.Manifest) (string, string) {
		_, account := a.itemAccount(m)
		return a.agentProfileName(m.Agent), account
	}
	service.CheckoutPath = a.checkoutPath
	service.CheckoutHostPath = a.checkoutHostPath
	service.CheckoutSnapshot = a.checkoutSnapshot
	service.ConversationObserver = a.ConversationProjectionObserver
	if service.ConversationObserver == nil {
		service.ConversationObserver = a.observeConversation
	}
	service.RuntimeStateRoot = a.AgentRuntimeStateRoot
	service.RuntimeSocketRoot = a.AgentRuntimeSocketRoot
	if a.ItemCredentials != nil {
		service.Credentials = itemCredentials{a.ItemCredentials}
	}
	return service
}
func (a *App) attentionService() *attentioncore.Service {
	return attentioncore.New(a.Store, a.ResolveItem, a.now)
}
func (a *App) viewService() *viewapp.Service { return viewapp.New(a.Store) }
func (a *App) terminalService() *terminaladapter.Service {
	service := terminaladapter.New(a.Store, a.Tmux, a.ResolveItem, a.ensureWorkspaceCheckout, func(runtime *model.AgentRuntime) (bool, string) {
		ownership := a.primaryAgentService().ObserveOwnership(runtime)
		return ownership.ProcessAlive, ownership.Mode
	}, a.now)
	// Tmux runs on the host: its session directory is the host checkout.
	service.CheckoutPath = a.checkoutHostPath
	// Host shells are launched directly by tmux. Only their cwd comes from
	// the slot; shell settings must not depend on a daemon or claim fence.
	// An enclosing slot's windows are shells in the slot: tmux starts each
	// through the daemon-owned slot shell helper, which checks the claim.
	service.ShellCommand = func(m model.Manifest) []string {
		c := m.Checkout.Claim
		if c == nil || !workspacecore.Enclosing(*c) {
			return nil
		}
		self := strings.TrimSpace(a.SelfPath)
		if self == "" {
			self = "wi"
		}
		return []string{self, "internal-slot-shell", "--item", m.ID, "--claim", c.ID, "--generation", strconv.FormatUint(c.Generation, 10)}
	}
	return service
}
func (a *App) now() time.Time {
	if a.Clock == nil {
		return time.Now()
	}
	return a.Clock.Now()
}

// CompositionResult reports resources assembled by adapter porcelain or a
// cross-cutting use case. A core workspace primitive may return this shared
// envelope with only Checkout populated; it never populates adapter/runtime
// fields itself.
type CompositionResult struct {
	WorkItemID    string              `json:"work_item_id"`
	Checkout      model.Checkout      `json:"checkout"`
	Terminal      *TerminalResult     `json:"terminal,omitempty"`
	Conversation  *model.Conversation `json:"conversation,omitempty"`
	AgentLaunched bool                `json:"agent_launched,omitempty"`
	AgentRuntime  *model.AgentRuntime `json:"agent_runtime,omitempty"`
	Manifest      model.Manifest      `json:"manifest"`
	// ReadOnly reports a terminal entered as an observer because another
	// client controls the agent.
	ReadOnly bool           `json:"read_only,omitempty"`
	Control  *ControlResult `json:"control,omitempty"`
	Warnings []string       `json:"warnings"`
}
