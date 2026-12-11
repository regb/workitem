package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/agentdriver/discovery"
	"github.com/regb/workitem/internal/agentdriver/loginfile"
	"github.com/regb/workitem/internal/version"
)

type Config struct {
	Executable string   `json:"executable,omitempty"`
	Extensions []string `json:"extensions,omitempty"`
	Model      string   `json:"model,omitempty"`
	Reasoning  string   `json:"reasoning,omitempty"`
}

func Run(ctx context.Context) error {
	socket := os.Getenv(driverprotocol.BootstrapSocketEnv)
	request, reply, err := driverprotocol.ConnectRequest(ctx, socket, driverprotocol.Hello{ProtocolVersion: driverprotocol.Version, Driver: "pi", DriverVersion: version.BuildIdentity()})
	if err != nil {
		return fmt.Errorf("connect to wi driver bootstrap: %w", err)
	}
	respondError := func(err error) error {
		_ = reply(driverprotocol.Response{ProtocolVersion: driverprotocol.Version, Error: err.Error()})
		return err
	}
	if request.ProtocolVersion != driverprotocol.Version || request.Driver != "pi" {
		return respondError(fmt.Errorf("incompatible Pi driver request"))
	}
	if request.Operation == driverprotocol.OperationConfigDiscover {
		result, err := discovery.Executable("pi", "Pi", "pi")
		if err != nil {
			return respondError(err)
		}
		return reply(driverprotocol.Response{ProtocolVersion: driverprotocol.Version, ConfigDiscovery: &result})
	}
	if request.Operation == driverprotocol.OperationConfigValidate {
		if _, err := parseConfig(request.Config); err != nil {
			return respondError(fmt.Errorf("invalid Pi configuration: %w", err))
		}
		return reply(driverprotocol.Response{ProtocolVersion: driverprotocol.Version, ConfigValidation: &driverprotocol.ConfigValidationResult{Valid: true}})
	}
	if request.Operation == driverprotocol.OperationConfigModels {
		config, err := parseConfig(request.Config)
		if err != nil {
			return respondError(fmt.Errorf("invalid Pi configuration: %w", err))
		}
		catalog, err := ModelCatalog(ctx, config)
		if err != nil {
			return respondError(err)
		}
		return reply(driverprotocol.Response{ProtocolVersion: driverprotocol.Version, ModelCatalog: &catalog})
	}
	if request.Operation == driverprotocol.OperationModelInvoke {
		config, err := parseConfig(request.Config)
		if err != nil {
			return respondError(fmt.Errorf("invalid Pi configuration: %w", err))
		}
		if request.Invoke == nil {
			return respondError(fmt.Errorf("model.invoke needs a request"))
		}
		text, err := Invoke(ctx, config, *request.Invoke)
		if err != nil {
			return respondError(err)
		}
		return reply(driverprotocol.Response{ProtocolVersion: driverprotocol.Version, Invoke: &driverprotocol.ModelInvokeResult{Text: text}})
	}
	if request.Operation == driverprotocol.OperationRuntimeModes {
		if _, err := parseConfig(request.Config); err != nil {
			return respondError(fmt.Errorf("invalid Pi configuration: %w", err))
		}
		modes := RuntimeModes()
		return reply(driverprotocol.Response{ProtocolVersion: driverprotocol.Version, RuntimeModes: &modes})
	}
	if request.Operation != driverprotocol.OperationLaunch {
		result, err := handleConversationOperation(ctx, request)
		if err != nil {
			return respondError(err)
		}
		return reply(driverprotocol.Response{ProtocolVersion: driverprotocol.Version, Conversation: &result})
	}
	if request.Launch == nil {
		return respondError(fmt.Errorf("Pi launch request is required"))
	}
	return launch(ctx, *request.Launch, func(ready driverprotocol.Ready) error {
		return reply(driverprotocol.Response{ProtocolVersion: driverprotocol.Version, Ready: &ready, Error: ready.Error})
	})
}

func parseConfig(raw json.RawMessage) (Config, error) {
	var config Config
	if len(raw) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&config); err != nil {
			return Config{}, err
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			return Config{}, fmt.Errorf("one configuration object required")
		}
	}
	config.Executable = strings.TrimSpace(config.Executable)
	if config.Executable == "" {
		config.Executable = "pi"
	}
	config.Model = strings.TrimSpace(config.Model)
	config.Reasoning = strings.TrimSpace(config.Reasoning)
	if config.Reasoning != "" && !validReasoningLevel(config.Reasoning) {
		return Config{}, fmt.Errorf("invalid Pi reasoning level %q", config.Reasoning)
	}
	return config, nil
}

func launch(ctx context.Context, request driverprotocol.LaunchRequest, reply func(driverprotocol.Ready) error) error {
	config, err := parseConfig(request.Config)
	if err != nil {
		_ = reply(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version, Error: "invalid Pi configuration: " + err.Error()})
		return err
	}
	resolved, err := exec.LookPath(config.Executable)
	if err != nil {
		_ = reply(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version, Error: err.Error()})
		return err
	}
	mode := agent.Mode(request.Runtime.Mode)
	if !mode.Valid() {
		err := fmt.Errorf("invalid Pi runtime mode %q", mode)
		_ = reply(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version, Error: err.Error()})
		return err
	}
	// An account's login on the placement: Pi's auth.json becomes the
	// shared file, whose lock orders the refreshes of every agent using it.
	if err := linkAccountLogin(request.Environment); err != nil {
		_ = reply(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version, Error: err.Error()})
		return err
	}
	skillPaths, cleanup, err := exportSkills(ctx, request.Skills)
	if err != nil {
		_ = reply(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version, Error: err.Error()})
		return err
	}
	defer cleanup()
	capabilities := agent.CapabilitiesForMode(mode)
	if err := reply(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version, BackendPath: resolved, Capabilities: driverprotocol.Capabilities{LiveContent: true, IdleGuard: true, ImageInput: true, BundledSkills: true, NativeTUI: capabilities.NativeTUI, Headless: capabilities.Headless, Streaming: capabilities.Streaming, Prompt: true, Steering: capabilities.Steering, FollowUp: capabilities.FollowUp, Cancel: capabilities.Cancel, Monitor: capabilities.Monitor, Control: driverprotocol.ControlStructured, Settings: liveSettings}}); err != nil {
		return err
	}
	environment := request.Environment
	if environment == nil {
		environment = map[string]string{}
	}
	environment["PI_CODING_AGENT_SESSION_DIR"] = filepath.Dir(request.Conversation.Locator)
	client := New(resolved)
	return client.ExecMode(ctx, ExecSpec{SessionPath: request.Conversation.Locator, Mode: mode, CWD: request.Runtime.CWD, LogPath: request.Runtime.LogPath, WorkItemID: request.Runtime.WorkItemID, RuntimeID: request.Runtime.ID, ControlSocketPath: request.Runtime.ControlSocketPath, EventSocketPath: request.Runtime.EventSocketPath, Env: environment, Extensions: config.Extensions, Skills: skillPaths, Model: config.Model, Reasoning: config.Reasoning, AppendSystemPrompt: request.AppendSystemPrompt, ProjectTrusted: request.ProjectTrusted})
}

// validReasoningLevel accepts the whole ladder: Pi's --thinking levels match
// it, and Pi clamps them to each model.
func validReasoningLevel(value string) bool {
	return slices.Contains(driverprotocol.ReasoningLevels, value)
}

// linkAccountLogin links auth.json in Pi's agent directory to the login
// file the launch environment names, if it names one: the account's own
// agent directory on the host, the slot's own in an enclosed slot.
func linkAccountLogin(environment map[string]string) error {
	login := environment[loginfile.Variable]
	if login == "" {
		return nil
	}
	delete(environment, loginfile.Variable)
	dir := environment["PI_CODING_AGENT_DIR"]
	if dir == "" {
		dir = os.Getenv("PI_CODING_AGENT_DIR")
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("find Pi's agent directory: %w", err)
		}
		dir = filepath.Join(home, ".pi", "agent")
	}
	if err := loginfile.Link(login, filepath.Join(dir, "auth.json")); err != nil {
		return fmt.Errorf("Pi account login: %w", err)
	}
	return nil
}
