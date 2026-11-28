package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/credential"
	"os"
	"strings"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/agentdriver"
	agentcore "github.com/regb/workitem/internal/app/core/primaryagent"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/skills"
	"sort"
)

func (a *App) AgentExec(ctx context.Context, itemID, conversationID, runtimeID string, mode agent.Mode) error {
	manifest, err := a.Store.LoadManifest(itemID)
	if err != nil {
		return err
	}
	agentName := a.agentProfileName(manifest.Agent)
	definition, ok := a.Agents()[agentName]
	if !ok {
		return fmt.Errorf("agent definition %q is not configured", agentName)
	}
	driverDefinition, ok := a.DriversConfig[definition.Driver]
	if !ok {
		return fmt.Errorf("agent driver %q is not configured", definition.Driver)
	}
	// The item's own settings (model, reasoning) apply to every runtime.
	configJSON, err := json.Marshal(a.driverConfig(definition, manifest.AgentSettings))
	if err != nil {
		return fmt.Errorf("encode agent driver configuration: %w", err)
	}
	driverPath := driverDefinition.Command
	var driverArgs []string
	if driverPath == "" {
		bundled := a.BundledDriverCommands[definition.Driver]
		driverPath, driverArgs = bundled.Path, append([]string(nil), bundled.Args...)
	}
	if driverPath == "" {
		return fmt.Errorf("agent driver %q has no executable", definition.Driver)
	}
	if a.RunAgentDriver == nil {
		return fmt.Errorf("agent driver runner is not configured")
	}
	return a.primaryAgentService().Execute(ctx, itemID, conversationID, runtimeID, mode, func(ctx context.Context, spec agentcore.ExecutionSpec) error {
		projectTrusted, err := a.agentProjectTrusted(ctx, spec.WorkItemID, spec.CWD)
		if err != nil {
			return fmt.Errorf("verify agent project trust: %w", err)
		}
		events, err := driverprotocol.ListenEvents(spec.EventSocketPath)
		if err != nil {
			return fmt.Errorf("listen for agent driver events: %w", err)
		}
		relayDone := make(chan struct{})
		go func() {
			defer close(relayDone)
			client := a.coordinatorClient()
			for request := range events.Requests() {
				event := request.Event
				if event.ProtocolVersion != driverprotocol.RuntimeVersion || event.RuntimeID != spec.RuntimeID || event.WorkItemID != spec.WorkItemID {
					request.Respond(fmt.Errorf("runtime event identity does not match its launch"))
					continue
				}
				forwardCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
				_, err := client.IngestRuntimeEvent(forwardCtx, coordinator.RuntimeSemanticEvent{ID: event.EventID, RuntimeID: event.RuntimeID, WorkItemID: event.WorkItemID, Type: event.Type, Timestamp: event.Timestamp, CommandID: event.CommandID, RequestID: event.RequestID, Role: event.Role, ToolName: event.ToolName, Failed: event.Failed, Outcome: event.Outcome, AgentState: event.AgentState, LeafID: event.LeafID, Readiness: event.Readiness, ReasonCode: event.ReasonCode, UsageProvider: event.UsageProvider, DeliveryState: event.DeliveryState, Settings: event.Settings, NativeIDs: event.NativeIDs})
				cancel()
				request.Respond(runtimeRelayError(err))

			}
		}()
		environment := map[string]string{"WI_ID": spec.WorkItemID, "WI_DIR": a.Store.ItemDir(spec.WorkItemID), "WI_WORKTREE": spec.CWD, "WI_AGENT_RUNTIME_ID": spec.RuntimeID, "WI_AGENT_MODE": string(spec.Mode), "WI_AGENT_CONTROL_SOCKET": spec.ControlSocketPath, "WI_AGENT_EVENT_SOCKET": spec.EventSocketPath, "WI_AGENT_CONVERSATION_DIR": spec.ConversationDir}
		// The agent and everything it runs act as the item: wi reads the
		// credential from this file.
		if spec.CredentialPath != "" {
			environment[credential.FileVariable] = spec.CredentialPath
		}
		format := ""
		if manifest.PrimaryConversation != nil {
			format = manifest.PrimaryConversation.Format
		}
		request := driverprotocol.LaunchRequest{ProtocolVersion: driverprotocol.Version, Driver: definition.Driver, Agent: agentName, Config: configJSON, Skills: a.agentSkills(ctx, manifest.Repository.ID), AppendSystemPrompt: appendSystemPrompt(a.AgentConfig.AppendSystemPrompt, manifest), ProjectTrusted: projectTrusted, Runtime: driverprotocol.Runtime{ID: spec.RuntimeID, WorkItemID: spec.WorkItemID, Mode: driverprotocol.Mode(spec.Mode), CWD: spec.CWD, ControlSocketPath: spec.ControlSocketPath, EventSocketPath: spec.EventSocketPath, LogPath: spec.LogPath}, Conversation: driverprotocol.Conversation{ID: conversationID, Locator: spec.ConversationLocator, Format: format}, Environment: environment}
		slot, err := a.workspaceSlots().Slot(ctx, manifest)
		if err != nil {
			_ = events.Close()
			<-relayDone
			return err
		}
		driverCtx := agentdriver.WithExecutor(ctx, func(ctx context.Context, path string, args, env []string) error {
			code, err := slot.Exec(ctx, workspacecore.ExecRequest{
				Argv: append([]string{path}, args...), Environment: env,
				Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
				InheritProcessGroup: true,
			})
			if err != nil {
				return err
			}
			if code != 0 {
				return fmt.Errorf("agent driver exited with code %d", code)
			}
			return ctx.Err()
		})
		runErr := a.RunAgentDriver(driverCtx, driverPath, driverArgs, request, driverProcessEnvironment(os.Environ()), func(ready driverprotocol.Ready) error {
			runtime, err := a.Store.LoadAgentRuntime(spec.WorkItemID)
			if err != nil {
				return err
			}
			if runtime == nil || runtime.ID != spec.RuntimeID {
				return fmt.Errorf("agent runtime ownership changed during driver startup")
			}
			runtime.Capabilities = model.RuntimeCapabilities{LiveContent: ready.Capabilities.LiveContent, IdleGuard: ready.Capabilities.IdleGuard, ImageInput: ready.Capabilities.ImageInput, NativeTUI: ready.Capabilities.NativeTUI, Headless: ready.Capabilities.Headless, Streaming: ready.Capabilities.Streaming, Prompt: ready.Capabilities.Prompt, Steering: ready.Capabilities.Steering, FollowUp: ready.Capabilities.FollowUp, Cancel: ready.Capabilities.Cancel, Monitor: ready.Capabilities.Monitor, Control: ready.Capabilities.Control, Settings: append([]string(nil), ready.Capabilities.Settings...), Answer: ready.Capabilities.Answer}
			runtime.UpdatedAt = a.now()
			return a.Store.SaveAgentRuntime(ctx, spec.WorkItemID, *runtime)
		})
		_ = events.Close()
		<-relayDone
		return runErr
	})
}

// Runtime event producers must not mistake a coordinator transport failure for
// rejection of their ownership. Definitive daemon errors still fence old owners.
func runtimeRelayError(err error) error {
	if err == nil {
		return nil
	}
	var protocol *coordinator.ProtocolError
	var compatibility *coordinator.CompatibilityError
	if (errors.As(err, &protocol) && protocol.Code != "database_error") || errors.As(err, &compatibility) {
		return err
	}
	return &driverprotocol.EventRejectedError{Message: err.Error(), Retryable: true}
}

func driverProcessEnvironment(environment []string) []string {
	result := make([]string, 0, len(environment))
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "WI_DAEMON_SOCKET", "WI_DAEMON_PROTOCOL", "WI_BUILD_IDENTITY":
			continue
		}
		result = append(result, entry)
	}
	return result
}

// agentSkills adds static registered assets without running plugin executables.
func (a *App) agentSkills(ctx context.Context, repositoryID string) []driverprotocol.Skill {
	if a.Plugins == nil {
		return skills.Bundled()
	}
	instructions, err := a.Plugins.Instructions(ctx, repositoryID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wi: plugin instructions unavailable: %v\n", err)
		return skills.Bundled()
	}
	names := []string{}
	for name := range instructions {
		names = append(names, name)
	}
	sort.Strings(names)
	sections := []skills.PluginSection{}
	for _, name := range names {
		sections = append(sections, skills.PluginSection{Name: name, Markdown: instructions[name]})
	}
	return skills.WithPluginSections(skills.Bundled(), sections)
}
