package primaryagent

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
)

type Store interface {
	LoadAgentRuntime(string) (*model.AgentRuntime, error)
	LoadTerminalRuntime(string) (*model.TerminalRuntime, error)
	SaveTerminalRuntime(context.Context, string, model.TerminalRuntime) error
	SaveAgentRuntime(context.Context, string, model.AgentRuntime) error
	SaveManifest(context.Context, model.Manifest) error
	AppendEvent(context.Context, string, model.Event) error
	ItemDir(string) string
}
type Process interface {
	Alive(int) bool
	Info(int) (model.ProcessInfo, error)
	TerminateGroup(int) error
	FindDescendant(int, []string) (model.ProcessInfo, bool, error)
}

type Git interface {
	Head(context.Context, string) (string, error)
	StatusPorcelain(context.Context, string) (string, error)
	CurrentBranch(context.Context, string) (string, error)
}

type Tmux interface {
	HasSession(context.Context, string) (bool, error)
	PaneInfo(context.Context, string) (model.TerminalPaneInfo, error)
}
type Resolver func(context.Context, contract.ResolveOptions) (model.Manifest, error)
type ConversationObserver func(context.Context, model.Manifest, time.Time) (ConversationStatus, []string)

type Service struct {
	store                Store
	process              Process
	git                  Git
	tmux                 Tmux
	resolve              Resolver
	newID                func() (string, error)
	now                  func() time.Time
	busy                 func(context.Context, string) (bool, error)
	ConversationObserver ConversationObserver
	// CheckoutPath, CheckoutHostPath and CheckoutSnapshot are supplied by
	// composition. The agent core does not inspect workspace claims or run
	// checkout-side Git itself. CheckoutPath is the checkout in the slot, the
	// agent's working directory; CheckoutHostPath is the checkout on the
	// host, which tmux reports pane directories against.
	CheckoutPath      func(model.Manifest) string
	CheckoutHostPath  func(model.Manifest) string
	CheckoutSnapshot  func(context.Context, model.Manifest) (contract.WorktreeSnapshot, error)
	RuntimeStateRoot  string
	RuntimeSocketRoot string
	// Credentials records the hash of the credential each runtime is given.
	// Without it runtimes get no credential, as in tests without a daemon.
	Credentials Credentials
	// Profile names the agent profile an item starts with and its account.
	Profile func(model.Manifest) (profile, account string)
}

// Credentials issues a runtime its item credential: it writes the file at
// path and records the credential as the item's current one.
type Credentials interface {
	IssueItemCredential(itemID, runtimeID, path string) error
}

func New(st Store, p Process, git Git, tmux Tmux, r Resolver, newID func() (string, error), now func() time.Time, busy func(context.Context, string) (bool, error)) *Service {
	return &Service{store: st, process: p, git: git, tmux: tmux, resolve: r, newID: newID, now: now, busy: busy}
}

// OwnershipStatus distinguishes verified process ownership from its live control channel.
type OwnershipStatus struct {
	RuntimeID        string `json:"runtime_id,omitempty"`
	Mode             string `json:"mode,omitempty"`
	HostPID          int    `json:"host_pid,omitempty"`
	ProcessAlive     bool   `json:"process_alive"`
	IdentityVerified bool   `json:"identity_verified"`
	ControlAvailable bool   `json:"control_available"`
}

type RuntimeStatusResult struct {
	WorkItemID   string              `json:"work_item_id"`
	Runtime      *model.AgentRuntime `json:"runtime,omitempty"`
	Ownership    OwnershipStatus     `json:"ownership"`
	Online       bool                `json:"online"`
	Capabilities agent.Capabilities  `json:"capabilities"`
	Warnings     []string            `json:"warnings"`
}

func (s *Service) ObserveOwnership(runtime *model.AgentRuntime) OwnershipStatus {
	if runtime == nil {
		return OwnershipStatus{}
	}
	status := OwnershipStatus{RuntimeID: runtime.ID, Mode: runtime.Mode, HostPID: runtime.HostPID}
	if strings.TrimSpace(runtime.ID) == "" || runtime.HostPID <= 0 || s.process == nil {
		return status
	}
	info, err := s.process.Info(runtime.HostPID)
	if err != nil || info.State == "Z" {
		return status
	}
	status.IdentityVerified = runtime.HostProcessGroup != 0 && info.StartedAs(runtime.HostStartTime) && info.PGRP == runtime.HostProcessGroup
	if !status.IdentityVerified {
		return status
	}
	status.ProcessAlive = true
	if status.ProcessAlive && strings.TrimSpace(runtime.WorkItemID) != "" {
		_, err := os.Stat(s.ControlSocketPath(runtime.WorkItemID, runtime))
		status.ControlAvailable = err == nil
	}
	return status
}

func (s *Service) RuntimeStatus(ctx context.Context, opts contract.ResolveOptions) (RuntimeStatusResult, error) {
	m, e := s.resolve(ctx, opts)
	if e != nil {
		return RuntimeStatusResult{}, e
	}
	r, e := s.store.LoadAgentRuntime(m.ID)
	if e != nil {
		return RuntimeStatusResult{}, e
	}
	ownership := s.ObserveOwnership(r)
	res := RuntimeStatusResult{WorkItemID: m.ID, Runtime: r, Ownership: ownership, Online: ownership.ProcessAlive, Warnings: []string{}}
	if r == nil {
		return res, nil
	}
	if _, err := agent.ParseMode(r.Mode); err != nil {
		res.Warnings = append(res.Warnings, err.Error())
	}
	res.Capabilities = r.Capabilities
	return res, nil
}
