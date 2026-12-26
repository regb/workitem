package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/credential"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/agentdriver"
	agentcore "github.com/regb/workitem/internal/app/core/primaryagent"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/leftovers"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/skills"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"path/filepath"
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
		// The values of the secrets the placement and the profile's account
		// name go into the driver's environment, which the agent inherits,
		// and nowhere else; so does the account's configuration directory.
		logins, err := a.resolveAgentEnvironment(ctx, manifest)
		if err != nil {
			return err
		}
		secretNames := slices.Sorted(maps.Keys(logins.Secrets))
		driverEnv := withVariables(withVariables(driverProcessEnvironment(os.Environ()), logins.Variables), logins.Secrets)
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
				if coordinator.HostRuntimeEvent(event.Type) {
					request.Respond(fmt.Errorf("a driver may not send %s events", event.Type))
					continue
				}
				forwardCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
				_, err := client.IngestRuntimeEvent(forwardCtx, coordinator.RuntimeSemanticEvent{ID: event.EventID, RuntimeID: event.RuntimeID, WorkItemID: event.WorkItemID, Type: event.Type, Timestamp: event.Timestamp, CommandID: event.CommandID, RequestID: event.RequestID, Role: event.Role, ToolName: event.ToolName, Failed: event.Failed, Outcome: event.Outcome, AgentState: event.AgentState, LeafID: event.LeafID, Readiness: event.Readiness, ReasonCode: event.ReasonCode, UsageProvider: event.UsageProvider, DeliveryState: event.DeliveryState, Settings: event.Settings, NativeIDs: event.NativeIDs})
				cancel()
				request.Respond(runtimeRelayError(err))

			}
		}()
		environment := map[string]string{"WI_ID": spec.WorkItemID, "WI_DIR": a.Store.ItemDir(spec.WorkItemID), "WI_WORKTREE": spec.CWD, "WI_AGENT_RUNTIME_ID": spec.RuntimeID, "WI_AGENT_MODE": string(spec.Mode), "WI_AGENT_CONTROL_SOCKET": spec.ControlSocketPath, "WI_AGENT_EVENT_SOCKET": spec.EventSocketPath, "WI_AGENT_CONVERSATION_DIR": spec.ConversationDir}
		// What the agent leaves running is found by its claim when the item
		// releases its worktree.
		if manifest.Checkout.Claim != nil {
			environment[leftovers.Variable] = manifest.Checkout.Claim.ID
		}
		// The agent and everything it runs act as the item: wi reads the
		// credential from this file.
		if spec.CredentialPath != "" {
			environment[credential.FileVariable] = spec.CredentialPath
		}
		if logins.Managed {
			environment[agentdriver.ManagedConfigVariable] = "1"
		}
		// A login file's path, never its content: the driver links or
		// copies the agent's own login file to it.
		maps.Copy(environment, logins.Launch)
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
		// The checkout's own environment, under everything wi sets: loaded in
		// the slot, for the slot.
		checkoutEnv, err := a.slotCheckoutEnvironment(ctx, manifest, slot)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: %s\n", checkoutEnvironmentWarning(err))
		}
		for key := range logins.Variables {
			delete(checkoutEnv, key)
		}
		for key := range logins.Secrets {
			delete(checkoutEnv, key)
		}
		driverEnv = withVariables(driverEnv, checkoutEnv)
		checkoutNames := slices.Collect(maps.Keys(checkoutEnv))
		onReady := func(ready driverprotocol.Ready) error {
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
		}
		if claim := manifest.Checkout.Claim; claim != nil && claim.Placement.Relayed() {
			// The driver prepares the agent for a slot of its own, as in any
			// enclosing slot.
			environment["WI_SLOT_ISOLATION"] = slot.Isolation()
			request.Environment = environment
			explicit, err := a.explicitVariableNames(ctx, manifest)
			explicit = append(append(explicit, secretNames...), checkoutNames...)
			if err == nil {
				err = a.execRelayed(ctx, manifest, slot, spec, explicit, func(driverCtx context.Context, relayReady func(driverprotocol.Ready)) error {
					return a.RunAgentDriver(driverCtx, driverPath, driverArgs, request, driverEnv, func(ready driverprotocol.Ready) error {
						if err := onReady(ready); err != nil {
							return err
						}
						relayReady(ready)
						return nil
					})
				})
			}
			_ = events.Close()
			<-relayDone
			return err
		}
		enclosed := manifest.Checkout.Claim != nil && workspacecore.Enclosing(*manifest.Checkout.Claim)
		var grants []slotprotocol.Grant
		var explicit []string
		if enclosed {
			environment["WI_SLOT_ISOLATION"] = slot.Isolation()
			environment[credential.APISocketVariable] = a.APISocketPath
			request.Environment = environment
			grants = agentGrants(spec, a.APISocketPath)
			// The account's login directory, which every agent of the
			// placement shares: the driver's lock file sits beside it.
			if logins.LoginDir != "" {
				if err := os.MkdirAll(logins.LoginDir, 0o700); err != nil {
					_ = events.Close()
					<-relayDone
					return fmt.Errorf("prepare account login directory: %w", err)
				}
				grants = append(grants, slotprotocol.Grant{Path: logins.LoginDir, Access: slotprotocol.GrantWrite})
			}
			// A configured driver may be another executable than wi.
			if filepath.IsAbs(driverPath) {
				grants = append(grants, slotprotocol.Grant{Path: filepath.Clean(driverPath), Access: slotprotocol.GrantExecute})
			}
			// The agent the profile names, which the driver runs.
			if executable := profileExecutable(configJSON); executable != "" {
				grants = append(grants, slotprotocol.Grant{Path: executable, Access: slotprotocol.GrantExecute})
			}
			if explicit, err = a.explicitVariableNames(ctx, manifest); err != nil {
				_ = events.Close()
				<-relayDone
				return err
			}
			explicit = append(append(explicit, secretNames...), checkoutNames...)
		}
		driverCtx := agentdriver.WithExecutor(ctx, func(ctx context.Context, path string, args, env []string) error {
			argv := append([]string{path}, args...)
			if enclosed && spec.Mode == agent.ModeTUI {
				return a.execInPrivateTmux(ctx, slot, spec, argv, env, grants, explicit)
			}
			code, err := slot.Exec(ctx, workspacecore.ExecRequest{
				Argv: argv, Environment: env, Explicit: explicit, Grants: grants,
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
		runErr := a.RunAgentDriver(driverCtx, driverPath, driverArgs, request, driverEnv, onReady)
		_ = events.Close()
		<-relayDone
		return runErr
	})
}

// profileExecutable is the absolute executable an agent profile's settings
// name, if any.
func profileExecutable(config json.RawMessage) string {
	var settings struct {
		Executable string `json:"executable"`
	}
	if json.Unmarshal(config, &settings) != nil || !filepath.IsAbs(settings.Executable) {
		return ""
	}
	return filepath.Clean(settings.Executable)
}

// agentGrants are what an agent in an enclosing slot reaches of the host:
// its runtime's socket directory (control, events, the driver's bootstrap
// and hook sockets), its own credential file, its conversation directory,
// its runtime log, and the daemon's public socket.
func agentGrants(spec agentcore.ExecutionSpec, apiSocket string) []slotprotocol.Grant {
	grants := []slotprotocol.Grant{}
	if spec.ControlSocketPath != "" {
		grants = append(grants, slotprotocol.Grant{Path: filepath.Dir(spec.ControlSocketPath), Access: slotprotocol.GrantListen})
	}
	if spec.EventSocketPath != "" && filepath.Dir(spec.EventSocketPath) != filepath.Dir(spec.ControlSocketPath) {
		grants = append(grants, slotprotocol.Grant{Path: filepath.Dir(spec.EventSocketPath), Access: slotprotocol.GrantListen})
	}
	if spec.CredentialPath != "" {
		grants = append(grants, slotprotocol.Grant{Path: spec.CredentialPath, Access: slotprotocol.GrantRead})
	}
	if spec.ConversationDir != "" {
		grants = append(grants, slotprotocol.Grant{Path: spec.ConversationDir, Access: slotprotocol.GrantWrite})
	}
	if spec.LogPath != "" {
		grants = append(grants, slotprotocol.Grant{Path: spec.LogPath, Access: slotprotocol.GrantWrite})
	}
	if apiSocket != "" {
		grants = append(grants, slotprotocol.Grant{Path: apiSocket, Access: slotprotocol.GrantConnect})
	}
	return grants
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

// execInPrivateTmux runs a TUI agent's driver in a tmux server of its own,
// started in the slot, with no prefix key and no status line. The runtime's
// terminal shows its one session through the tmux client this exec runs.
// The driver types into its own pane through that server's socket; the
// user's tmux socket, which would let it type into every pane, never enters
// the slot. The server's socket is in the runtime's socket directory, which
// is short enough for a socket address and already granted.
func (a *App) execInPrivateTmux(ctx context.Context, slot workspacecore.Slot, spec agentcore.ExecutionSpec, argv, env []string, grants []slotprotocol.Grant, explicit []string) error {
	digest := sha256.Sum256([]byte(spec.RuntimeID))
	socket := filepath.Join(filepath.Dir(spec.ControlSocketPath), "tmux-"+hex.EncodeToString(digest[:4])+".sock")
	tmux, command := privateTmux(socket, argv)
	defer func() {
		// The client ending (a cancelled runtime) leaves the server and the
		// driver running; stop them.
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = slot.Exec(stop, workspacecore.ExecRequest{Argv: append(append([]string(nil), tmux...), "kill-server"), Environment: env, Explicit: explicit, Grants: grants, Terminals: true, Stdout: io.Discard, Stderr: io.Discard})
		_ = os.Remove(socket)
	}()
	code, err := slot.Exec(ctx, workspacecore.ExecRequest{
		Argv: command, Environment: env, Explicit: explicit, Grants: grants,
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		InheritProcessGroup: true,
		// The private tmux makes its pane's terminal: the only exec
		// allowed pseudo-terminals.
		Terminals: true,
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("agent tmux exited with code %d", code)
	}
	return ctx.Err()
}

// privateTmux is the command of a TUI agent's private tmux on socket,
// whose one session runs argv in a pane the user's terminal shows: the
// tmux prefix that reaches its server, and the command that starts it, with
// the options session of its new-session.
func privateTmux(socket string, argv []string, session ...string) ([]string, []string) {
	tmux := []string{"tmux", "-S", socket, "-f", "/dev/null"}
	command := append(append([]string(nil), tmux...),
		"start-server", ";",
		"set-option", "-g", "status", "off", ";",
		"set-option", "-g", "prefix", "None", ";",
		"set-option", "-g", "prefix2", "None", ";",
		"set-option", "-g", "escape-time", "0", ";",
		// What the agent prints stays in its pane: no clipboard set from
		// it (OSC 52), no sequence passed through to the user's terminal,
		// no title.
		"set-option", "-g", "set-clipboard", "external", ";",
		"set-option", "-g", "allow-passthrough", "off", ";",
		"set-option", "-g", "set-titles", "off", ";",
		"new-session", "-s", "agent")
	command = append(append(command, session...), "--")
	return tmux, append(command, argv...)
}
