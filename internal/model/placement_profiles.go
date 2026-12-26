package model

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// PlacementProfile names a slot driver and the policy used for new claims.
// Settings on existing claims never change when a profile is edited.
type PlacementProfile struct {
	Name            string         `json:"name"`
	Driver          string         `json:"driver"`
	Label           string         `json:"label,omitempty"`
	Config          map[string]any `json:"config,omitempty"`
	PassEnvironment []string       `json:"pass_environment,omitempty"`
	// Environment sets variables for the agents and commands of items placed
	// with the profile, over every other source.
	Environment map[string]string `json:"environment,omitempty"`
	// EnvironmentSecrets maps environment variables to the names of
	// secrets the daemon stores: the agents of items placed with the
	// profile get each secret's value in their environment. The profile
	// holds only names.
	EnvironmentSecrets map[string]string `json:"environment_secrets,omitempty"`
	CheckoutMode       string            `json:"checkout_mode"`
	Isolation          string            `json:"isolation"`
	// A profile no longer says whether its slots are reused: every driver
	// whose slots persist reuses them. A stored "reuse" value is ignored on
	// read and dropped when the profiles are next written.
	// PoolLimit is the most slots the profile keeps at once, running and
	// stopped, across repositories; zero sets no limit. A claim beyond it
	// is refused until another item's slot is released.
	PoolLimit int `json:"pool_limit,omitempty"`
	// WarmLimit is the most released slots the profile keeps warm for
	// each repository; nil keeps DefaultWarmLimit, zero keeps none. A
	// release beyond it destroys its slot instead of parking it. Unlike
	// PoolLimit it never refuses a claim: it bounds what idle slots hold
	// after a peak.
	WarmLimit *int `json:"warm_limit,omitempty"`
	// OrphanTimeoutSeconds is how long an agent in a relayed slot works on
	// while its host cannot reach it, before the slot stops it; zero keeps
	// DefaultOrphanTimeout.
	OrphanTimeoutSeconds int `json:"orphan_timeout_seconds,omitempty"`
}

// DefaultOrphanTimeout is the orphan timeout of a profile that sets none: a
// host asleep for a night comes back to its agents.
const DefaultOrphanTimeout = 24 * time.Hour

// MaxOrphanTimeout bounds a profile's orphan timeout.
const MaxOrphanTimeout = 30 * 24 * time.Hour

// DefaultWarmLimit is the warm limit of a profile that sets none, the
// built-in local profile's included. A burst of parallel work leaves as
// many warm slots as it held; four per repository keeps the common case
// (a few items started one after another) warm, while a VM's slot of
// several gigabytes cannot pile up past about 16 GB per profile and
// repository.
const DefaultWarmLimit = 4

// WarmSlots is the profile's warm limit.
func (p PlacementProfile) WarmSlots() int {
	if p.WarmLimit == nil {
		return DefaultWarmLimit
	}
	return *p.WarmLimit
}

type PlacementProfiles struct {
	Owner string `json:"owner,omitempty"`
	// Default is the profile of new items in a repository without a default
	// of its own; empty is local.
	Default            string             `json:"default,omitempty"`
	RepositoryDefaults map[string]string  `json:"repository_defaults,omitempty"`
	Revision           uint64             `json:"revision"`
	Profiles           []PlacementProfile `json:"profiles"`
}

// MaxPoolLimit bounds a profile's pool limit.
const MaxPoolLimit = 1000

var placementProfileName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
var placementEnvironmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
var secretName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ValidSecretName checks a stored secret's name: lowercase letters, digits,
// '-' and '_', starting with a letter or digit, at most 64 characters. It
// is never a path.
func ValidSecretName(name string) bool { return secretName.MatchString(name) }

func ValidPlacementProfileName(name string) bool { return placementProfileName.MatchString(name) }
func LocalPlacementProfile() PlacementProfile {
	return PlacementProfile{Name: ExecutorLocal, Driver: "host", CheckoutMode: "worktree", Isolation: "none"}
}
func (p PlacementProfiles) Find(name string) (PlacementProfile, bool) {
	if name == ExecutorLocal {
		return LocalPlacementProfile(), true
	}
	at := slices.IndexFunc(p.Profiles, func(p PlacementProfile) bool { return p.Name == name })
	if at < 0 {
		return PlacementProfile{}, false
	}
	return p.Profiles[at], true
}

// DefaultFor names the profile of a repository's new items: its own default,
// else the installation's, else local.
func (p PlacementProfiles) DefaultFor(repository string) string {
	return cmp.Or(p.RepositoryDefaults[repository], p.Default, ExecutorLocal)
}
func IsolationRank(isolation string) int {
	switch isolation {
	case "none":
		return 0
	case "process":
		return 1
	case "container":
		return 2
	case "vm":
		return 3
	}
	return -1
}
func (p PlacementProfile) Validate() error {
	if !ValidPlacementProfileName(p.Name) || p.Name == ExecutorLocal {
		return fmt.Errorf("placement profile name must start with a lowercase letter, contain only lowercase letters, digits and '-', and not be local")
	}
	if !placementProfileName.MatchString(p.Driver) {
		return fmt.Errorf("placement profile needs a driver")
	}
	if len([]rune(p.Label)) > 80 {
		return fmt.Errorf("placement label exceeds 80 characters")
	}
	if p.CheckoutMode != "worktree" && p.CheckoutMode != "clone" {
		return fmt.Errorf("checkout mode must be worktree or clone")
	}
	if IsolationRank(p.Isolation) < 0 {
		return fmt.Errorf("unknown placement isolation %q", p.Isolation)
	}
	// A worktree shares the host's files with every process in the slot.
	if p.Isolation != "none" && p.CheckoutMode == "worktree" {
		return fmt.Errorf("a shared worktree cannot claim isolation")
	}
	if p.PoolLimit < 0 || p.PoolLimit > MaxPoolLimit {
		return fmt.Errorf("pool limit must be between 0 (no limit) and %d", MaxPoolLimit)
	}
	if p.WarmLimit != nil && (*p.WarmLimit < 0 || *p.WarmLimit > MaxPoolLimit) {
		return fmt.Errorf("warm limit must be between 0 (keep none warm) and %d", MaxPoolLimit)
	}
	if p.OrphanTimeoutSeconds < 0 || p.OrphanTimeoutSeconds > int(MaxOrphanTimeout/time.Second) {
		return fmt.Errorf("orphan timeout must be between 1 second and %d days", MaxOrphanTimeout/(24*time.Hour))
	}
	if p.PoolLimit > 0 && p.Driver == "host" {
		return fmt.Errorf("the host driver's worktrees have no pool limit")
	}
	if len(p.PassEnvironment) > 64 {
		return fmt.Errorf("too many passed environment variables")
	}
	for _, name := range p.PassEnvironment {
		if !placementEnvironmentName.MatchString(name) || strings.HasPrefix(name, "WI_") {
			return fmt.Errorf("invalid passed environment variable %q", name)
		}
	}
	if err := ValidatePlacementEnvironment(p.Environment); err != nil {
		return err
	}
	return ValidatePlacementEnvironmentSecrets(p.EnvironmentSecrets, p.Environment)
}

// ValidatePlacementEnvironmentSecrets checks a profile's mapping of
// environment variables to secret names: at most 64, variables named as
// for its environment and not also set there, secrets by valid names.
func ValidatePlacementEnvironmentSecrets(secrets, env map[string]string) error {
	if len(secrets) > 64 {
		return fmt.Errorf("too many placement environment secrets")
	}
	for variable, secret := range secrets {
		if !placementEnvironmentName.MatchString(variable) || strings.HasPrefix(variable, "WI_") {
			return fmt.Errorf("invalid placement environment variable %q", variable)
		}
		if _, ok := env[variable]; ok {
			return fmt.Errorf("placement environment variable %q is set both as a value and from a secret", variable)
		}
		if !ValidSecretName(secret) {
			return fmt.Errorf("invalid secret name %q for placement environment variable %q", secret, variable)
		}
	}
	return nil
}

// ValidatePlacementEnvironment checks a profile's environment: at most 64
// variables, named as the shell names them, none of wi's own WI_*, with
// values of at most 4096 bytes and no NUL.
func ValidatePlacementEnvironment(env map[string]string) error {
	if len(env) > 64 {
		return fmt.Errorf("too many placement environment variables")
	}
	for name, value := range env {
		if !placementEnvironmentName.MatchString(name) || strings.HasPrefix(name, "WI_") {
			return fmt.Errorf("invalid placement environment variable %q", name)
		}
		if len(value) > 4096 || strings.ContainsRune(value, 0) {
			return fmt.Errorf("invalid value for placement environment variable %q", name)
		}
	}
	return nil
}

type PlacementSource struct {
	Driver  string          `json:"driver"`
	Config  json.RawMessage `json:"config"`
	Command []string        `json:"command"`
	Path    string          `json:"path,omitempty"`
}

// Placement pins the resolved profile and driver identity for one claim.
type Placement struct {
	DriverCommand []string        `json:"driver_command,omitempty"`
	Handle        json.RawMessage `json:"handle,omitempty"`
	Root          string          `json:"root,omitempty"`
	Profile       string          `json:"profile"`
	Driver        string          `json:"driver"`
	Isolation     string          `json:"isolation"`
	// DriverIsolation is what the driver enforces, which may be more than
	// the profile claims in Isolation.
	DriverIsolation string          `json:"driver_isolation,omitempty"`
	CheckoutMode    string          `json:"checkout_mode"`
	Config          json.RawMessage `json:"config,omitempty"`
	PassEnvironment []string        `json:"pass_environment,omitempty"`
	// Environment is the profile's, as it was when the claim was made.
	Environment map[string]string `json:"environment,omitempty"`
	// EnvironmentSecrets is the profile's mapping of variables to secret
	// names, as it was when the claim was made: names only, resolved when
	// an agent runtime starts.
	EnvironmentSecrets map[string]string `json:"environment_secrets,omitempty"`
	// OrphanTimeoutSeconds is the profile's, as it was when the claim was
	// made; zero is the default.
	OrphanTimeoutSeconds int    `json:"orphan_timeout_seconds,omitempty"`
	DriverPath           string `json:"driver_path,omitempty"`
	// Transport is how an agent in the slot reaches its runtime host and
	// the daemon: TransportDirect through shared sockets, TransportRelayed
	// through a slot agent over the driver's exec.
	Transport string `json:"transport,omitempty"`
	SlotID    string `json:"slot_id"`
	// Address says where the slot is, as its driver names it.
	Address string `json:"address,omitempty"`
	State   string `json:"state"`
	OS      string `json:"os,omitempty"`
	Arch    string `json:"arch,omitempty"`
	// Labels are the pool labels the slot is created with, pinned at the
	// claim: a retried create labels it as the first attempt would have.
	Labels map[string]string `json:"labels,omitempty"`
	// Reused: the claim took a warm slot another claim released. It is
	// cleaned before use.
	Reused bool `json:"reused,omitempty"`
	// ClaimID is the claim that pinned this placement: what wi put in the
	// slot under another claim is not trusted under this one.
	ClaimID string `json:"claim_id,omitempty"`
}

// Transports of a placement.
const (
	TransportDirect  = "direct"
	TransportRelayed = "relayed"
)

// OrphanTimeout is how long an agent in the slot works on without its host.
func (p *Placement) OrphanTimeout() time.Duration {
	if p == nil || p.OrphanTimeoutSeconds <= 0 {
		return DefaultOrphanTimeout
	}
	return time.Duration(p.OrphanTimeoutSeconds) * time.Second
}

// Relayed reports a placement whose agent is reached through a slot agent.
func (p *Placement) Relayed() bool { return p != nil && p.Transport == TransportRelayed }

func (m Manifest) PlacementProfileName() string {
	if m.Checkout.Claim != nil && m.Checkout.Claim.Placement != nil {
		return m.Checkout.Claim.Placement.Profile
	}
	if name := m.Checkout.Specification.Executor; name != "" {
		return name
	}
	return ExecutorLocal
}

// Enclosed reports a claim whose slot encloses its processes: what they
// reach of the host is what their driver's policy and each exec's grants
// allow, and their environment is only what is passed on purpose. The
// exec environment filter, the grants, the refusal to run a command as a
// person and the API socket variable all follow from it.
//
// Every slot is enclosed unless it says otherwise: only one that shares
// this host's sockets and whose driver declares no isolation is not.
func (c WorkspaceClaim) Enclosed() bool {
	p := c.Placement
	if p == nil || p.Driver == "host" {
		return false
	}
	return p.Relayed() || p.DriverIsolation != "none"
}
