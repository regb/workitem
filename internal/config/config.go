package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/options"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/priority"
)

const (
	DefaultMaxDeepWorkActive  = 2
	DefaultRepositoryFolders  = 2
	DefaultAppendSystemPrompt = "This conversation belongs to a Wi work item. Read its task with `wi show` and inspect task context with `wi show --json`. File unrelated work as a separate item; do not change lifecycle, workspaces, or terminals without the user's authorization."
	DefaultUsageLimitMessage  = "Continue where you left off."
	DefaultStartupMessage     = "Read this work item's description with `wi show`. Work on the task it describes. Run relevant checks and report the outcome."
)

type Config struct {
	DeepWork    DeepWorkConfig                    `json:"deep_work"`
	Item        ItemConfig                        `json:"item"`
	List        ListConfig                        `json:"list"`
	Agent       AgentConfig                       `json:"agent"`
	AgentStatus AgentStatusConfig                 `json:"agent_status"`
	Attention   AttentionConfig                   `json:"attention"`
	Daemon      DaemonConfig                      `json:"daemon"`
	Database    DatabaseConfig                    `json:"database"`
	Repo        RepoConfig                        `json:"repo"`
	Drivers     map[string]DriverDefinitionConfig `json:"drivers"`
	SlotDrivers map[string]SlotDriverConfig       `json:"slot_drivers,omitempty"`
	Plugins     map[string]plugin.Registration    `json:"plugins,omitempty"`
	// PluginSettings holds the registered options from [plugins.NAME] tables,
	// resolved with schema defaults. Registration fields are in Plugins.
	PluginSettings map[string]map[string]any `json:"-"`
	optionOrigins  map[string]string
}

// DaemonConfig says how the coordinator daemon runs. Managed means a service
// manager such as systemd or launchd owns it: wi never starts, stops or
// replaces it, and refuses a client of another build instead of replacing
// the daemon; the service manager restarts it.
type DaemonConfig struct {
	Managed bool `json:"managed" toml:"managed"`
}

// ReceiptRetentionVariable, in the daemon's environment, overrides
// database.receipt_retention.
const ReceiptRetentionVariable = "WI_RECEIPT_RETENTION"

// Bounds of the receipt retention: a retry comes within minutes, or once a
// sleeping computer wakes.
const (
	DefaultReceiptRetention = "7d"
	MinimumReceiptRetention = time.Hour
	receiptRetentionForever = "forever"
	maximumRetentionDays    = 36500
)

// DatabaseConfig says what the daemon keeps in its database. ReceiptRetention
// is how long a retried command returns its first result: a number of days
// (7d), a Go duration (36h), or forever.
type DatabaseConfig struct {
	ReceiptRetention string `json:"receipt_retention"`
}

// ParseReceiptRetention reads a retention; zero is forever.
func ParseReceiptRetention(text string) (time.Duration, error) {
	if text == receiptRetentionForever {
		return 0, nil
	}
	retention, err := time.ParseDuration(text)
	if count, found := strings.CutSuffix(text, "d"); found {
		var days int
		if days, err = strconv.Atoi(count); err == nil && days > maximumRetentionDays {
			err = fmt.Errorf("too long")
		}
		retention = time.Duration(days) * 24 * time.Hour
	}
	if err != nil {
		return 0, fmt.Errorf("invalid receipt retention %q: use a number of days such as 7d, a duration such as 36h, or forever", text)
	}
	if retention < MinimumReceiptRetention {
		return 0, fmt.Errorf("receipt retention %q is too short: retries need at least 1h", text)
	}
	return retention, nil
}

// ApplyDaemonEnvironment overrides settings with the variables of the
// daemon's environment. An empty variable overrides nothing.
func (cfg *Config) ApplyDaemonEnvironment(env map[string]string) error {
	if text := strings.TrimSpace(env[ReceiptRetentionVariable]); text != "" {
		if _, err := ParseReceiptRetention(text); err != nil {
			return fmt.Errorf("%s: %w", ReceiptRetentionVariable, err)
		}
		cfg.Database.ReceiptRetention = text
	}
	return nil
}

// Follow-upstream policies: what wi new does with the integration branch of
// a repository that has an upstream before recording the new item's base.
const (
	FollowUpstreamFastForward = "fast-forward"
	FollowUpstreamOff         = "off"
)

// RepoConfig says how registered repositories follow their upstream.
// FollowUpstream fast-forward fetches and fast-forwards the integration
// branch when an item is created, as wi repo sync does; off leaves it to
// explicit syncs and merges.
type RepoConfig struct {
	FollowUpstream string `json:"follow_upstream"`
}

type AgentConfig struct {
	AppendSystemPrompt string `json:"append_system_prompt"`
	StartupMessage     string `json:"startup_message"`
	// UsageLimitMessage is the follow-up of the usage blocker the daemon sets
	// when an agent stops on a usage limit: it is sent once quota is back.
	// Empty sets the blocker without a follow-up.
	UsageLimitMessage string `json:"usage_limit_message"`
}

// SlotDriverConfig registers trusted operator-owned driver executables.
type SlotDriverConfig struct {
	Command []string `json:"command"`
}

type DriverDefinitionConfig struct {
	Command  string         `json:"command,omitempty"`
	Defaults map[string]any `json:"defaults,omitempty"`
}
type ProjectConfig struct {
	Item      ItemConfig             `json:"item"`
	Workspace ProjectWorkspaceConfig `json:"workspace"`
}

// ProjectWorkspaceConfig declares how a checkout is set up. Declaring runs
// nothing: the operator enables it with plugins.setup.trust.
type ProjectWorkspaceConfig struct {
	Setup ProjectSetupConfig `json:"setup"`
	// Keep lists the checkout paths, relative to its root, that survive
	// when a warm slot is cleaned for another item: everything else Git
	// does not track is removed.
	Keep []string `json:"keep,omitempty"`
}
type ProjectSetupConfig struct {
	Run string `json:"run,omitempty"`
}
type ItemConfig struct {
	Defaults ItemDefaultsConfig `json:"defaults"`
}
type ItemDefaultsConfig struct {
	Labels []string `json:"labels,omitempty"`
}
type DeepWorkConfig struct {
	MaxActive int `json:"max_active"`
}
type ListConfig struct {
	RepositoryFolders int      `json:"repository_folders"`
	Labels            []string `json:"labels"`
}
type AttentionConfig struct {
	Priority string `json:"priority"`
}
type AgentStatusConfig struct {
	Markers AgentStatusMarkersConfig `json:"markers"`
}
type AgentStatusMarkersConfig struct {
	Busy    string `json:"busy,omitempty"`
	Idle    string `json:"idle,omitempty"`
	Problem string `json:"problem,omitempty"`
}

func Default() Config {
	return Config{Agent: AgentConfig{StartupMessage: DefaultStartupMessage, AppendSystemPrompt: DefaultAppendSystemPrompt, UsageLimitMessage: DefaultUsageLimitMessage}, DeepWork: DeepWorkConfig{MaxActive: DefaultMaxDeepWorkActive}, List: ListConfig{RepositoryFolders: DefaultRepositoryFolders}, Repo: RepoConfig{FollowUpstream: FollowUpstreamFastForward}, Database: DatabaseConfig{ReceiptRetention: DefaultReceiptRetention}, Attention: AttentionConfig{Priority: priority.DefaultStrategy}, Drivers: map[string]DriverDefinitionConfig{"pi": {Defaults: map[string]any{}}, "claude": {Defaults: map[string]any{}}, "antigravity": {Defaults: map[string]any{}}, "codex": {Defaults: map[string]any{}}}, PluginSettings: map[string]map[string]any{}}
}

// PluginRegistrations reads only installation metadata to build a declarative
// catalog before validating behavior settings. It never launches plugin code.
func PluginRegistrations(path string) (map[string]plugin.Registration, error) {
	root := map[string]any{}
	if strings.TrimSpace(path) != "" {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if err == nil {
			if err := toml.Unmarshal(data, &root); err != nil {
				return nil, err
			}
		}
	}
	raw, err := json.Marshal(root["plugins"])
	if err != nil {
		return nil, err
	}
	var registrations map[string]plugin.Registration
	if err := json.Unmarshal(raw, &registrations); err != nil {
		return nil, err
	}
	return registrations, nil
}
func Load(path string) (Config, []string, error) { return LoadWithRegistry(path, nil) }

// LoadDaemon reads only the [daemon] table, so that daemon commands follow it
// whatever the state of the rest of the configuration. A missing file is
// the default: an unmanaged daemon.
func LoadDaemon(path string) (DaemonConfig, error) {
	var file struct {
		Daemon DaemonConfig `toml:"daemon"`
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) || strings.TrimSpace(path) == "" {
		return DaemonConfig{}, nil
	}
	if err != nil {
		return DaemonConfig{}, fmt.Errorf("open config: %w", err)
	}
	if err := toml.Unmarshal(data, &file); err != nil {
		return DaemonConfig{}, fmt.Errorf("parse config: %w", err)
	}
	return file.Daemon, nil
}

// errAgentProfilesMoved points configuration that still defines agent
// profiles to where they live now.
var errAgentProfilesMoved = fmt.Errorf("agent profiles moved from config.toml to Wi's daemon: remove default_agent and the [agents.NAME] tables from config.toml, then add profiles with wi agent profile add NAME --driver DRIVER (see wi help agent profile) or in wi web Settings → Agents")

func LoadWithRegistry(path string, registry *options.Registry) (Config, []string, error) {
	cfg := Default()
	root := map[string]any{}
	warnings := []string{}
	if strings.TrimSpace(path) != "" {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return cfg, warnings, fmt.Errorf("open config: %w", err)
		}
		if err == nil {
			if err := toml.Unmarshal(data, &root); err != nil {
				return cfg, warnings, fmt.Errorf("parse config: %w", err)
			}
		}
	}
	for _, definition := range registry.Definitions() {
		for _, section := range definition.RetiredSections {
			if _, exists := root[section]; exists {
				return cfg, warnings, fmt.Errorf("[%s] is no longer supported; configure [plugins.%s] global defaults and wi repo settings explicitly", section, definition.Name)
			}
		}
	}
	if _, exists := root["extensions"]; exists {
		return cfg, warnings, fmt.Errorf("[extensions.NAME] has been merged into [plugins.NAME]; move those options into the plugin's table")
	}
	// Validate the typed core and preserve plugin options for registered schemas.
	known := map[string]map[string]bool{
		"deep_work": {"max_active": true}, "item": {"defaults": true}, "list": {"repository_folders": true, "labels": true}, "agent": {"startup_message": true, "append_system_prompt": true, "usage_limit_message": true}, "agent_status": {"markers": true}, "attention": {"priority": true},
		"daemon": {"managed": true}, "database": {"receipt_retention": true}, "repo": {"follow_upstream": true},
	}
	for section, value := range root {
		if keys, ok := known[section]; ok {
			if entries, ok := value.(map[string]any); ok {
				for key := range entries {
					if !keys[key] {
						warnings = append(warnings, "ignored unknown key "+section+"."+key)
					}
				}
			}
			continue
		}
		switch section {
		case "drivers", "slot_drivers", "plugins", "repositories", "agents", "default_agent":
		default:
			warnings = append(warnings, "ignored unknown key "+section)
		}
	}
	if _, exists := root["agents"]; exists {
		return cfg, warnings, errAgentProfilesMoved
	}
	if _, exists := root["default_agent"]; exists {
		return cfg, warnings, errAgentProfilesMoved
	}
	if _, exists := root["repositories"]; exists {
		return cfg, warnings, fmt.Errorf("repository overrides no longer belong in config.toml; use wi repo settings set NAME plugins.PLUGIN.OPTION VALUE explicitly")
	}
	data, err := json.Marshal(root)
	if err != nil {
		return cfg, warnings, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, warnings, fmt.Errorf("decode config: %w", err)
	}
	for name, d := range cfg.Drivers {
		for key, value := range d.Defaults {
			d.Defaults[key] = normalizeArray(value)
		}
		cfg.Drivers[name] = d
	}
	if err := Validate(cfg); err != nil {
		return cfg, warnings, err
	}
	cfg.PluginSettings, err = pluginSettings(root["plugins"])
	if err != nil {
		return cfg, warnings, err
	}
	w, err := registry.Validate(cfg.PluginSettings, false)
	warnings = append(warnings, w...)
	if err != nil {
		return cfg, warnings, err
	}
	cfg.optionOrigins = map[string]string{}
	for _, d := range registry.Definitions() {
		for _, o := range d.Options {
			cfg.optionOrigins["plugins."+d.Name+"."+o.Name] = "default"
		}
	}
	for name, values := range cfg.PluginSettings {
		for key := range values {
			cfg.optionOrigins["plugins."+name+"."+key] = "user"
		}
	}
	cfg.PluginSettings = registry.Resolve(cfg.PluginSettings, nil)
	sort.Strings(warnings)
	return cfg, warnings, nil
}

// pluginSettings takes the option keys of each [plugins.NAME] table, leaving
// the registration fields to plugin.Registration.
func pluginSettings(raw any) (map[string]map[string]any, error) {
	settings := map[string]map[string]any{}
	if raw == nil {
		return settings, nil
	}
	tables, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("plugins must be a table of [plugins.NAME] tables")
	}
	for name, value := range tables {
		table, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("plugins.%s must be a table", name)
		}
		for key, option := range table {
			if plugin.RegistrationKeys[key] {
				continue
			}
			if settings[name] == nil {
				settings[name] = map[string]any{}
			}
			settings[name][key] = option
		}
	}
	// Decode like the rest of the configuration, keeping JSON numbers.
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	settings = map[string]map[string]any{}
	if err := decoder.Decode(&settings); err != nil {
		return nil, err
	}
	return settings, nil
}

func (cfg Config) PluginOrigins() map[string]string {
	result := map[string]string{}
	for key, value := range cfg.optionOrigins {
		result[key] = value
	}
	return result
}

func normalizeArray(value any) any {
	if entries, ok := value.([]any); ok {
		stringsOnly := make([]string, len(entries))
		for i, entry := range entries {
			text, ok := entry.(string)
			if !ok {
				return value
			}
			stringsOnly[i] = text
		}
		return stringsOnly
	}
	return value
}

func (cfg Config) ResolvedPluginSettings(registry *options.Registry) map[string]map[string]any {
	return registry.Resolve(cfg.PluginSettings, nil)
}
func Validate(cfg Config) error {
	for name, driver := range cfg.SlotDrivers {
		if !model.ValidPlacementProfileName(name) || name == "host" {
			return fmt.Errorf("slot driver name %q is invalid or built in", name)
		}
		if len(driver.Command) == 0 || len(driver.Command) > 32 || strings.TrimSpace(driver.Command[0]) == "" {
			return fmt.Errorf("slot_drivers.%s.command must name an executable", name)
		}
		for _, arg := range driver.Command {
			if strings.ContainsRune(arg, 0) {
				return fmt.Errorf("slot driver command contains NUL")
			}
		}
	}
	if strings.ContainsRune(cfg.Agent.AppendSystemPrompt, 0) {
		return fmt.Errorf("agent.append_system_prompt must not contain NUL")
	}
	if strings.ContainsRune(cfg.Agent.UsageLimitMessage, 0) || len(cfg.Agent.UsageLimitMessage) > model.MaxFollowUpLength {
		return fmt.Errorf("agent.usage_limit_message must be text of up to %d bytes", model.MaxFollowUpLength)
	}
	if strings.TrimSpace(cfg.Agent.StartupMessage) == "" {
		return fmt.Errorf("agent.startup_message must not be empty")
	}
	if cfg.DeepWork.MaxActive < 0 {
		return fmt.Errorf("deep_work.max_active must be nonnegative")
	}
	if _, err := model.NormalizeLabels(cfg.Item.Defaults.Labels); err != nil {
		return fmt.Errorf("item.defaults.labels: %w", err)
	}
	if cfg.List.RepositoryFolders < 1 {
		return fmt.Errorf("list.repository_folders must be at least 1")
	}
	if strings.TrimSpace(cfg.Attention.Priority) == "" {
		return fmt.Errorf("attention.priority must not be empty")
	}
	if _, err := priority.Rank(cfg.Attention.Priority, nil); err != nil {
		return err
	}
	if _, err := ParseReceiptRetention(cfg.Database.ReceiptRetention); err != nil {
		return fmt.Errorf("database.receipt_retention: %w", err)
	}
	if cfg.Repo.FollowUpstream != FollowUpstreamFastForward && cfg.Repo.FollowUpstream != FollowUpstreamOff {
		return fmt.Errorf("repo.follow_upstream must be %q or %q", FollowUpstreamFastForward, FollowUpstreamOff)
	}
	for name, plugin := range cfg.Plugins {
		if _, err := options.New(options.Definition{Name: name}); err != nil {
			return fmt.Errorf("plugin name %q must be lowercase letters, digits, or '-'", name)
		}
		if len(plugin.Command) > 0 && strings.TrimSpace(plugin.Command[0]) == "" {
			return fmt.Errorf("plugins.%s.command must name an executable", name)
		}
	}
	return nil
}
