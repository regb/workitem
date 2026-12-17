// Package codex is the bundled driver for OpenAI's Codex CLI, which wi runs
// through `codex app-server`: JSON-RPC over standard input and output
// headless, and over a unix socket shared with Codex's own TUI in a pane.
// Codex's rollout file is the native conversation; the driver links it to
// the conversation's locator and runs each runtime in an overlay CODEX_HOME
// of its own (see home.go).
package codex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agentdriver/discovery"
	"github.com/regb/workitem/internal/version"
)

// Name is the driver's name in profiles and conversations.
const Name = "codex"

// Config is a Codex profile: the CLI to run, the model and reasoning effort
// it starts with, Codex's own sandbox and approval policy, and further
// `-c key=value` configuration overrides. Empty values leave Codex's own
// choice, except the sandbox and approvals: wi runs agents unattended inside
// its own placement isolation, so they default to full access and no
// approvals, as wi's other drivers do.
type Config struct {
	Executable string   `json:"executable,omitempty"`
	Model      string   `json:"model,omitempty"`
	Reasoning  string   `json:"reasoning,omitempty"`
	Sandbox    string   `json:"sandbox,omitempty"`
	Approval   string   `json:"approval,omitempty"`
	Overrides  []string `json:"overrides,omitempty"`
}

var (
	sandboxModes   = []string{"read-only", "workspace-write", "danger-full-access"}
	approvalModes  = []string{"untrusted", "on-request", "never"}
	defaultSandbox = "danger-full-access"
	defaultApprove = "never"
)

func parseConfig(raw json.RawMessage) (Config, error) {
	var c Config
	if len(raw) > 0 {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&c); err != nil {
			return c, err
		}
		var extra any
		if d.Decode(&extra) != io.EOF {
			return c, fmt.Errorf("one configuration object required")
		}
	}
	c.Executable = strings.TrimSpace(c.Executable)
	if c.Executable == "" {
		c.Executable = "codex"
	}
	for _, value := range []string{c.Model, c.Reasoning} {
		if strings.HasPrefix(value, "-") || strings.ContainsAny(value, "\r\n\x00") || len(value) > 256 {
			return c, fmt.Errorf("invalid Codex setting %q", value)
		}
	}
	if c.Sandbox == "" {
		c.Sandbox = defaultSandbox
	} else if !contains(sandboxModes, c.Sandbox) {
		return c, fmt.Errorf("Codex sandbox must be one of %s", strings.Join(sandboxModes, ", "))
	}
	if c.Approval == "" {
		c.Approval = defaultApprove
	} else if !contains(approvalModes, c.Approval) {
		return c, fmt.Errorf("Codex approval must be one of %s", strings.Join(approvalModes, ", "))
	}
	if len(c.Overrides) > 64 {
		return c, fmt.Errorf("at most 64 Codex configuration overrides")
	}
	for _, o := range c.Overrides {
		key, _, ok := strings.Cut(o, "=")
		if !ok || strings.TrimSpace(key) == "" || strings.HasPrefix(o, "-") || strings.ContainsAny(o, "\r\n\x00") || len(o) > 4096 {
			return c, fmt.Errorf("Codex override %q must be key=value", o)
		}
		// The driver owns where conversations go and how the agent is
		// reached; an override could send them elsewhere.
		switch strings.TrimSpace(key) {
		case "sessions_dir", "model_provider", "experimental_resume", "cli_auth_credentials_store":
			return c, fmt.Errorf("Codex override %q is managed by wi", key)
		}
	}
	return c, nil
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

// RuntimeModes reports Codex's modes: headless, with structured control
// through the app-server. Model and reasoning change live, from the next
// turn.
func RuntimeModes() protocol.RuntimeModes {
	// Both modes are structured: in a terminal, Codex's TUI and wi are two
	// clients of one app server.
	modes := []protocol.Mode{protocol.ModeTUI, protocol.ModeHeadless}
	return protocol.RuntimeModes{
		Modes: map[protocol.Mode]protocol.ModeCapabilities{
			protocol.ModeTUI:      {Control: protocol.ControlStructured, Terminal: true, ImageInput: true},
			protocol.ModeHeadless: {Control: protocol.ControlStructured, ImageInput: true},
		},
		Settings: map[string]protocol.SettingChange{
			protocol.SettingModel:     {OnResume: true, Live: modes},
			protocol.SettingReasoning: {OnResume: true, Live: modes},
		},
	}
}

// Run serves one driver operation for the daemon.
func Run(ctx context.Context) error {
	request, reply, err := protocol.ConnectRequest(ctx, os.Getenv(protocol.BootstrapSocketEnv), protocol.Hello{ProtocolVersion: protocol.Version, Driver: Name, DriverVersion: version.BuildIdentity()})
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_ = reply(protocol.Response{ProtocolVersion: protocol.Version, Error: err.Error()})
		return err
	}
	if request.ProtocolVersion != protocol.Version || request.Driver != Name {
		return fail(fmt.Errorf("incompatible Codex driver request"))
	}
	if request.Operation == protocol.OperationConfigDiscover {
		result, err := discovery.Executable(Name, "Codex", "codex")
		if err != nil {
			return fail(err)
		}
		return reply(protocol.Response{ProtocolVersion: protocol.Version, ConfigDiscovery: &result})
	}
	config, err := parseConfig(request.Config)
	if err != nil {
		return fail(err)
	}
	switch request.Operation {
	case protocol.OperationConfigValidate:
		return reply(protocol.Response{ProtocolVersion: protocol.Version, ConfigValidation: &protocol.ConfigValidationResult{Valid: true}})
	case protocol.OperationConfigModels:
		catalog, err := ModelCatalog(ctx, config)
		if err != nil {
			return fail(err)
		}
		return reply(protocol.Response{ProtocolVersion: protocol.Version, ModelCatalog: &catalog})
	case protocol.OperationModelInvoke:
		if request.Invoke == nil {
			return fail(fmt.Errorf("model.invoke needs a request"))
		}
		answer, err := Invoke(ctx, config, *request.Invoke)
		if err != nil {
			return fail(err)
		}
		return reply(protocol.Response{ProtocolVersion: protocol.Version, Invoke: &answer})
	case protocol.OperationRuntimeModes:
		modes := RuntimeModes()
		return reply(protocol.Response{ProtocolVersion: protocol.Version, RuntimeModes: &modes})
	case protocol.OperationLaunch:
		if request.Launch == nil {
			return fail(fmt.Errorf("Codex launch request is required"))
		}
		config, err = parseConfig(request.Launch.Config)
		if err != nil {
			return fail(err)
		}
		return launch(ctx, *request.Launch, config, func(ready protocol.Ready) error {
			return reply(protocol.Response{ProtocolVersion: protocol.Version, Ready: &ready, Error: ready.Error})
		})
	}
	result, err := conversationOperation(ctx, request)
	if err != nil {
		return fail(err)
	}
	return reply(protocol.Response{ProtocolVersion: protocol.Version, Conversation: &result})
}

// historyLimit is the most messages one history page holds.
const historyLimit = 200

// rolloutFormat names the conversation format: the locator is a hard link
// to Codex's rollout of the conversation's thread.
const rolloutFormat = "codex-rollout-v1"

func conversationOperation(_ context.Context, r protocol.Request) (protocol.ConversationResponse, error) {
	var result protocol.ConversationResponse
	if r.Conversation == nil {
		return result, fmt.Errorf("conversation request required")
	}
	c := r.Conversation
	switch r.Operation {
	case protocol.OperationConversationCapabilities:
		result.Capabilities = &protocol.ConversationCapabilities{History: true, HistoryPaging: true, Usage: usageSupport()}
	case protocol.OperationConversationCreate:
		if c.ID == "" || strings.ContainsAny(c.ID, "/\\\x00\r\n") {
			return result, fmt.Errorf("invalid conversation identity")
		}
		digest := sha256.Sum256([]byte("wi-codex:" + c.ID))
		result.Conversation = protocol.Conversation{ID: c.ID, Locator: fmt.Sprintf("sessions/codex/%x/%s", digest[:16], locatorName), Format: rolloutFormat}
	case protocol.OperationConversationCWD:
		cwd, err := rolloutCWD(c.Path)
		result.CWD = cwd
		return result, err
	case protocol.OperationConversationFork:
		return result, forkConversation(c.SourcePath, c.TargetPath)
	case protocol.OperationConversationObserve:
		observed, warnings := observe(c.Path, c.Now)
		result.Observation, result.Warnings = &observed, warnings
	case protocol.OperationConversationDecode:
		result.Decoded = make([]bool, len(c.Lines))
		for i, line := range c.Lines {
			number := c.StartLine + uint64(i)
			if len(c.LineNumbers) == len(c.Lines) {
				number = c.LineNumbers[i]
			}
			var record rolloutLine
			if json.Unmarshal(line, &record) != nil || record.Type == "" {
				continue
			}
			result.Decoded[i] = true
			if f, ok := fact(number, record); ok {
				result.Facts = append(result.Facts, f)
			}
			if u, ok := usageRecord(number, record); ok {
				result.Usage = append(result.Usage, u)
			}
		}
	case protocol.OperationConversationHistory:
		if c.Subagent != "" {
			return result, fmt.Errorf("Codex history has no subagent conversations")
		}
		history, err := historyPage(c.Path, c.BeforeID, historyLimit)
		if err != nil {
			return result, err
		}
		result.History = &history
	default:
		return result, fmt.Errorf("unsupported Codex operation %q", r.Operation)
	}
	return result, nil
}
