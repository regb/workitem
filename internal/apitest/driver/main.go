// Command driver is a deterministic coding-agent driver for isolated API tests.
// It never calls a model or reads credentials.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	p "github.com/regb/workitem/agentdriver/protocol"
	pi "github.com/regb/workitem/internal/agentdriver/pi"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// driver is the driver the fake identifies as.
var driver = "pi"

func run(ctx context.Context) error {
	// Run through a link named claude-driver, or with APITEST_DRIVER=claude
	// where a slot renames it, it stands in for Claude, whose profiles may
	// name accounts.
	if strings.HasPrefix(filepath.Base(os.Args[0]), "claude") || os.Getenv("APITEST_DRIVER") == "claude" {
		driver = "claude"
	}
	request, reply, err := p.ConnectRequest(ctx, os.Getenv(p.BootstrapSocketEnv), p.Hello{ProtocolVersion: p.Version, Driver: driver, DriverVersion: "api-test"})
	if err != nil {
		return err
	}
	response := p.Response{ProtocolVersion: p.Version}
	fail := func(err error) error { response.Error = err.Error(); _ = reply(response); return err }
	switch request.Operation {
	case p.OperationConfigDiscover:
		response.ConfigDiscovery = &p.ConfigDiscoveryResult{Profiles: []p.DiscoveredAgentConfig{{Name: "pi", Label: "Test agent", Config: json.RawMessage(`{}`)}}}
	case p.OperationConfigValidate:
		var c map[string]any
		_ = json.Unmarshal(request.Config, &c)
		if c["model"] == "test/invalid-config" {
			return fail(fmt.Errorf("model %q does not suit this profile", c["model"]))
		}
		if reason, ok := c["reasoning"].(string); ok && reason != "" && !slices.Contains(p.ReasoningLevels, reason) {
			return fail(fmt.Errorf("invalid reasoning level %q", reason))
		}
		response.ConfigValidation = &p.ConfigValidationResult{Valid: true}
	case p.OperationRuntimeModes:
		modes := pi.RuntimeModes()
		response.RuntimeModes = &modes
	case p.OperationConfigModels:
		response.ModelCatalog = &p.ModelCatalog{Models: []p.ModelOption{{Value: "test/model", Label: "Test model", Reasoning: true, Levels: p.ReasoningLevels, ImageInput: true}}, ReasoningLevels: p.ReasoningLevels, Default: "test/model", DefaultReasoning: "medium"}
	case p.OperationModelInvoke:
		// The fake model answers with a title, or fails on request.
		if request.Invoke == nil || strings.Contains(request.Invoke.Prompt, "fail the model") {
			return fail(fmt.Errorf("fake model failure"))
		}
		response.Invoke = &p.ModelInvokeResult{Text: "Test suggested title", Usage: []p.UsageRecord{{Kind: p.UsageInvocation, Provider: "test", Model: "test-title", Timestamp: time.Now().UTC(), Requests: 1, Input: 50, Output: 5}}}
	case p.OperationLaunch:
		if request.Launch == nil {
			return fail(fmt.Errorf("missing launch"))
		}
		return launch(ctx, *request.Launch, reply)
	default:
		r := request.Conversation
		if r == nil {
			return fail(fmt.Errorf("missing conversation request"))
		}
		out := &p.ConversationResponse{}
		response.Conversation = out
		switch request.Operation {
		case p.OperationConversationCreate:
			c := pi.New("pi").NewConversation(r.ID)
			out.Conversation = p.Conversation{ID: c.ID, Locator: c.NativeLocator(), Format: c.Format}
		case p.OperationConversationCapabilities:
			out.Capabilities = &p.ConversationCapabilities{History: true, HistoryPaging: true, Usage: pi.UsageSupport()}
		case p.OperationConversationCWD:
			out.CWD, err = pi.New("pi").ConversationCWD(r.Path)
		case p.OperationConversationFork:
			err = pi.New("pi").ForkConversation(ctx, r.SourcePath, r.TargetPath, r.TargetCWD)
		case p.OperationConversationHistory:
			h, e := pi.ReadHistoryPage(ctx, r.Path, r.LeafID, r.BeforeID)
			out.History = &h
			err = e
		case p.OperationConversationObserve:
			observation, warnings := pi.ObserveConversationPath(r.Path, r.Now)
			out.Observation = &observation
			out.Warnings = warnings
		case p.OperationConversationDecode:
			out.Decoded = make([]bool, len(r.Lines))
			for i, line := range r.Lines {
				number := r.StartLine + uint64(i)
				if len(r.LineNumbers) == len(r.Lines) {
					number = r.LineNumbers[i]
				}
				fact, ok := pi.SummarizeConversationFact(number, line)
				out.Decoded[i] = ok
				if usage, ok := pi.UsageRecord(number, line); ok {
					out.Usage = append(out.Usage, usage)
				}
				if ok {
					out.Facts = append(out.Facts, fact)
				}
			}
		default:
			err = fmt.Errorf("unsupported operation %s", request.Operation)
		}
		if err != nil {
			return fail(err)
		}
	}
	return reply(response)
}
func launch(ctx context.Context, r p.LaunchRequest, reply func(p.Response) error) error {
	if err := os.MkdirAll(filepath.Dir(r.Conversation.Locator), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(r.Conversation.Locator, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	info, _ := file.Stat()
	if info.Size() == 0 {
		_ = json.NewEncoder(file).Encode(map[string]any{"type": "session", "version": 3, "id": r.Conversation.ID, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "cwd": r.Runtime.CWD})
	}
	var settings map[string]any
	_ = json.Unmarshal(r.Config, &settings)
	// A driver may report itself started before its agent listens, as Pi's
	// TUI bridge does: on request, the control socket comes a moment late.
	lateControl := settings["model"] == "test/late-control"
	var control *p.ControlServer
	if !lateControl {
		control, err = p.ListenControl(r.Runtime.ControlSocketPath)
		if err != nil {
			return err
		}
		defer control.Close()
	}
	content, err := p.ListenContent(p.ContentSocketPath(r.Runtime.ControlSocketPath), r.Runtime.ID, r.Runtime.WorkItemID, true)
	if err != nil {
		return err
	}
	defer content.Close()
	emit := func(event p.RuntimeEvent) error {
		event.ProtocolVersion = p.RuntimeVersion
		event.RuntimeID = r.Runtime.ID
		event.WorkItemID = r.Runtime.WorkItemID
		event.Timestamp = time.Now().UTC()
		event.EventID = fmt.Sprintf("fake-%d", time.Now().UnixNano())
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return p.SubmitEvent(ctx, r.Runtime.EventSocketPath, event)
	}
	content.Linked = func(requestID string, nativeIDs []string) {
		_ = emit(p.RuntimeEvent{Type: p.EventPromptSaved, RequestID: requestID, NativeIDs: nativeIDs})
	}
	if model, _ := settings["model"].(string); model == "test/fail-launch" {
		// A start that fails, on request.
		err := fmt.Errorf("the test agent refuses to launch")
		_ = reply(p.Response{ProtocolVersion: p.Version, Error: err.Error()})
		return err
	}
	if model, _ := settings["model"].(string); model == "test/exit-launch" {
		// A driver that dies without a word, on request.
		os.Exit(3)
	} else if delay, ok := strings.CutPrefix(model, "test/slow-start:"); ok {
		// A busy machine: the driver takes its time to report itself started.
		if wait, err := time.ParseDuration(delay); err == nil {
			time.Sleep(wait)
		}
	}
	caps := p.Capabilities{LiveContent: true, IdleGuard: true, ImageInput: true, BundledSkills: true, NativeTUI: r.Runtime.Mode == p.ModeTUI, Headless: r.Runtime.Mode == p.ModeHeadless, Streaming: true, Prompt: true, Steering: true, FollowUp: true, Cancel: true, Monitor: true, Control: p.ControlStructured, Settings: []string{"model", "reasoning"}, Answer: true}
	if emulated, _ := settings["emulated_tui"].(bool); emulated && r.Runtime.Mode == p.ModeTUI {
		caps.Control = p.ControlEmulated
		caps.Prompt = false
		caps.Steering = false
		caps.FollowUp = false
		caps.Cancel = false
		caps.Settings = nil
		caps.Answer = false
	}
	if err := reply(p.Response{ProtocolVersion: p.Version, Ready: &p.Ready{ProtocolVersion: p.Version, Capabilities: caps}}); err != nil {
		return err
	}
	if err := emit(p.RuntimeEvent{Type: p.EventRuntimeReady}); err != nil {
		return err
	}
	modelName, _ := settings["model"].(string)
	if modelName == "" {
		modelName = "test/model"
	}
	_ = emit(p.RuntimeEvent{Type: p.EventSettingsChanged, Settings: map[string]string{"model": modelName, "reasoning": "medium"}})
	var mu sync.Mutex
	busy := false
	// asked is the AskUserQuestion call waiting for an answer.
	asked := ""
	// A restarted agent goes on with its conversation.
	leaf := "-"
	counter := 0
	if data, err := os.ReadFile(r.Conversation.Locator); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			var entry struct{ Type, ID string }
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Type == "message" {
				counter++
				leaf = entry.ID
			}
		}
	}
	seen := map[string]bool{}
	unsentNotice, busyRefusals := "", 0
	appendMessage := func(role, text string) string {
		counter++
		entry := fmt.Sprintf("fake%08d", counter)
		var parent any
		if leaf != "-" {
			parent = leaf
		}
		message := map[string]any{"role": role, "content": []map[string]string{{"type": "text", "text": text}}}
		if role == "assistant" {
			message["stopReason"] = "stop"
			// Every answer uses the same tokens, at the price of a model wi
			// knows none of.
			message["provider"], message["model"] = "test", "test-model"
			message["usage"] = map[string]any{"input": 100, "output": 10, "cacheRead": 1000, "cacheWrite": 0, "cost": map[string]any{"total": 0.002}}
		}
		if role == "ask" {
			// An AskUserQuestion call, waiting for its answer.
			message = map[string]any{"role": "assistant", "stopReason": "toolUse", "content": []any{map[string]any{"type": "toolCall", "id": "ask-" + entry, "name": "AskUserQuestion", "arguments": map[string]any{"questions": []any{map[string]any{"question": "Which color?", "header": "Color", "multiSelect": false, "options": []any{map[string]any{"label": "Red", "description": "Warm"}, map[string]any{"label": "Blue", "description": "Cool"}}}}}}}}
		}
		if role == "answer" {
			message = map[string]any{"role": "toolResult", "toolCallId": text, "toolName": "AskUserQuestion", "content": []map[string]string{{"type": "text", "text": "answered"}}}
		}
		if role == "error" {
			// A provider refusal, as Pi records it: an empty failed reply,
			// from the fake "test" provider.
			message = map[string]any{"role": "assistant", "content": []any{}, "stopReason": "error", "errorMessage": text, "provider": "test"}
		}
		// Written, the entry is visible to the daemon's reader: no fsync,
		// which on macOS flushes the disk for every message and makes a
		// long turn take seconds once many tests run at once.
		_ = json.NewEncoder(file).Encode(map[string]any{"type": "message", "id": entry, "parentId": parent, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "message": message})
		leaf = entry
		return entry
	}
	if lateControl {
		// Ready and idle as far as its events go, and not yet listening.
		_ = emit(p.RuntimeEvent{Type: p.EventRuntimeStatus, Readiness: "ready", AgentState: "idle", LeafID: leaf})
		time.Sleep(1500 * time.Millisecond)
		control, err = p.ListenControl(r.Runtime.ControlSocketPath)
		if err != nil {
			return err
		}
		defer control.Close()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case request, ok := <-control.Requests():
			if !ok {
				return nil
			}
			c := request.Command
			mu.Lock()
			if c.RequireIdle && busy {
				mu.Unlock()
				request.Respond(p.NotIdle("test agent is busy"))
				continue
			}
			if settings["model"] == "test/busy-notice" && strings.HasPrefix(c.Message, "wi notice") && busyRefusals < 2 {
				// At work, as wi has yet to see, when notices first come.
				busyRefusals++
				mu.Unlock()
				request.Respond(p.NotIdle("test agent is busy; use steer or follow-up"))
				continue
			}
			if settings["model"] == "test/no-login" && c.Type == p.CommandPrompt {
				// Its agent refuses the message itself, as Pi without a login
				// for its model.
				mu.Unlock()
				_ = emit(p.RuntimeEvent{Type: p.EventCommandRejected, CommandID: c.ID, RequestID: c.RequestID, Failed: true, DeliveryState: "not_sent", ReasonCode: "native_auth_failed"})
				request.Respond(fmt.Errorf("test agent refused the message: no login"))
				continue
			}
			if c.Type == p.CommandAnswer {
				call := asked
				if call == "" || c.ToolCallID != call || c.Answers["Which color?"] == "" {
					mu.Unlock()
					request.Respond(fmt.Errorf("test agent is not waiting on that question"))
					continue
				}
				request.Respond(nil)
				asked = ""
				content.SetQuestion("", "", "")
				appendMessage("answer", call)
				answer := "Chosen: " + c.Answers["Which color?"]
				assistant := appendMessage("assistant", answer)
				busy = false
				current := leaf
				mu.Unlock()
				content.Update(p.EventMessageDelta, answer, "")
				content.MarkSaved(answer, []string{assistant})
				content.SetActivity("Idle")
				_ = emit(p.RuntimeEvent{Type: p.EventAgentSettled, Outcome: "completed", Readiness: "ready"})
				_ = emit(p.RuntimeEvent{Type: p.EventRuntimeStatus, Readiness: "ready", AgentState: "idle", LeafID: current})
				continue
			}
			if c.RequestID != "" && seen[c.RequestID] {
				mu.Unlock()
				request.Respond(nil)
				continue
			}
			if c.RequestID != "" {
				seen[c.RequestID] = true
			}
			mu.Unlock()
			request.Respond(nil)
			reason := ""
			if c.Type == p.CommandSet {
				reason = p.ReasonSettingApplied
			}
			if c.Type == p.CommandAbort {
				reason = p.ReasonAbortAccepted
			}
			if settings["model"] == "test/unsent-notice" && unsentNotice == "" && strings.HasPrefix(c.Message, "wi notice") {
				unsentNotice = c.ID
			}
			if settings["model"] == "test/not-sent" && c.Type == p.CommandPrompt || unsentNotice != "" && c.ID == unsentNotice {
				// It took the message and could not give it to its agent, as
				// Claude when its editor is not empty.
				_ = emit(p.RuntimeEvent{Type: p.EventCommandRejected, CommandID: c.ID, RequestID: c.RequestID, Failed: true, DeliveryState: "not_sent", ReasonCode: "delivery_failed"})
				continue
			}
			accepted := p.RuntimeEvent{Type: p.EventCommandAccepted, CommandID: c.ID, RequestID: c.RequestID, ReasonCode: reason}
			// Claude's messages wait for native submission, which the
			// fake confirms as it accepts them.
			if driver == "claude" {
				accepted.DeliveryState = "confirmed"
			}
			_ = emit(accepted)
			switch c.Type {
			case p.CommandShutdown:
				return nil
			case p.CommandSet:
				if c.Setting != nil {
					_ = emit(p.RuntimeEvent{Type: p.EventSettingsChanged, Settings: map[string]string{c.Setting.Name: c.Setting.Value}})
				}
			case p.CommandAbort:
				mu.Lock()
				busy = false
				current := leaf
				mu.Unlock()
				content.Update(p.EventMessageCompleted, "", "")
				content.SetActivity("Idle")
				_ = emit(p.RuntimeEvent{Type: p.EventAgentSettled, Outcome: "completed", Readiness: "ready"})
				_ = emit(p.RuntimeEvent{Type: p.EventRuntimeStatus, Readiness: "ready", AgentState: "idle", LeafID: current})
			case p.CommandPrompt, p.CommandSteer, p.CommandFollowUp:
				mu.Lock()
				busy = true
				user := appendMessage("user", c.Message)
				current := leaf
				mu.Unlock()
				content.PromptSaved(c.RequestID, []string{user})
				content.StartMessage()
				content.SetActivity("Thinking")
				_ = emit(p.RuntimeEvent{Type: p.EventAgentStarted, Readiness: "busy"})
				_ = emit(p.RuntimeEvent{Type: p.EventRuntimeStatus, Readiness: "busy", AgentState: "active", LeafID: current})
				if strings.Contains(c.Message, "hold") {
					continue
				}
				time.Sleep(30 * time.Millisecond)
				if strings.Contains(c.Message, "need approval") {
					// The agent's own checks hold a tool call for a person.
					mu.Lock()
					entry := appendMessage("ask", "")
					asked = "ask-" + entry
					mu.Unlock()
					content.SetQuestion(asked, p.QuestionToolApproval, `{"questions":[{"question":"Which color?","header":"Approval","multiSelect":false,"options":[{"label":"Red","description":"Allow"},{"label":"Blue","description":"Deny"}]}]}`)
					content.SetActivity("Waiting for your answer")
					_ = emit(p.RuntimeEvent{Type: p.EventRuntimeStatus, Readiness: "waiting_input", ReasonCode: "question_pending"})
					continue
				}
				if strings.Contains(c.Message, "ask me") {
					// The agent asks a question and waits for its answer.
					mu.Lock()
					entry := appendMessage("ask", "")
					asked = "ask-" + entry
					mu.Unlock()
					content.SetQuestion(asked, "AskUserQuestion", `{"questions":[{"question":"Which color?","header":"Color","multiSelect":false,"options":[{"label":"Red","description":"Warm"},{"label":"Blue","description":"Cool"}]}]}`)
					content.SetActivity("Waiting for your answer")
					_ = emit(p.RuntimeEvent{Type: p.EventRuntimeStatus, Readiness: "waiting_input", ReasonCode: "question_pending"})
					continue
				}
				if strings.Contains(c.Message, "usage limit") {
					// The provider refuses the turn: its usage limit is reached.
					mu.Lock()
					failed := appendMessage("error", "You have hit your usage limit")
					busy = false
					mu.Unlock()
					content.MarkSaved("", []string{failed})
					content.SetActivity("Idle")
					_ = emit(p.RuntimeEvent{Type: p.EventAgentSettled, Outcome: "failed", Failed: true, ReasonCode: "usage_limit", UsageProvider: "test", Readiness: "ready"})
					continue
				}
				if _, rest, ok := strings.Cut(c.Message, "write file "); ok {
					// An edit in the agent's working directory, wherever it runs.
					if name := strings.Fields(rest); len(name) > 0 && filepath.IsLocal(name[0]) {
						_ = os.WriteFile(filepath.Join(r.Runtime.CWD, name[0]), []byte("written by the agent\n"), 0644)
					}
				}
				if _, rest, ok := strings.Cut(c.Message, "long turn "); ok {
					// A turn of many steps before its answer, as a long
					// agent turn fills pages of history with its own work.
					if n, err := strconv.Atoi(strings.Fields(rest + " 0")[0]); err == nil {
						mu.Lock()
						for i := range min(n, 2000) {
							appendMessage("assistant", fmt.Sprintf("step %d", i+1))
						}
						mu.Unlock()
					}
				}
				if _, rest, ok := strings.Cut(c.Message, "work for "); ok {
					// A turn that takes its time, saving a numbered step every
					// tenth of a second, as the agent keeps working whatever
					// happens to the host.
					if fields := strings.Fields(rest); len(fields) > 0 {
						if length, err := time.ParseDuration(fields[0]); err == nil {
							for i := range int(length / (100 * time.Millisecond)) {
								mu.Lock()
								appendMessage("assistant", fmt.Sprintf("working %d", i+1))
								mu.Unlock()
								time.Sleep(100 * time.Millisecond)
							}
						}
					}
				}
				answer := "Echo: " + c.Message
				if _, rest, ok := strings.Cut(c.Message, "run command "); ok {
					// A command the agent runs, found on its PATH, in its
					// working directory: how a test acts as the agent in a
					// sandbox. Its output and status end the answer.
					if fields := strings.Fields(rest); len(fields) > 0 {
						cmd := exec.Command(fields[0], fields[1:]...)
						cmd.Dir = r.Runtime.CWD
						// The agent's environment, as a real driver gives
						// its agent's tools.
						cmd.Env = os.Environ()
						for key, value := range r.Environment {
							cmd.Env = append(cmd.Env, key+"="+value)
						}
						out, err := cmd.CombinedOutput()
						if fields[0] == "env" {
							out = withoutBuildHost(out)
						}
						status := -1
						if cmd.ProcessState != nil {
							status = cmd.ProcessState.ExitCode()
						}
						answer += fmt.Sprintf("\noutput: %s\nstatus: %d %v", strings.TrimSpace(string(out)), status, err)
					}
				}
				// A late reply reaches the conversation after the turn is
				// reported ended, as Claude's Stop hook may come before its
				// transcript has the reply.
				late := strings.Contains(c.Message, "late reply")
				if late {
					_ = emit(p.RuntimeEvent{Type: p.EventAgentSettled, Outcome: "completed", Readiness: "ready"})
					time.Sleep(700 * time.Millisecond)
				}
				content.Update(p.EventMessageDelta, answer, "")
				mu.Lock()
				assistant := appendMessage("assistant", answer)
				busy = false
				current = leaf
				mu.Unlock()
				content.MarkSaved(answer, []string{assistant})
				content.SetActivity("Idle")
				if !late {
					_ = emit(p.RuntimeEvent{Type: p.EventAgentSettled, Outcome: "completed", Readiness: "ready"})
				}
				_ = emit(p.RuntimeEvent{Type: p.EventRuntimeStatus, Readiness: "ready", AgentState: "idle", LeafID: current})
			}
		}
	}
}

// withoutBuildHost drops from env's output what a CI runner and a Nix shell
// set, which would fill the space a conversation's message has.
func withoutBuildHost(env []byte) []byte {
	var kept [][]byte
	for _, line := range bytes.Split(env, []byte("\n")) {
		noise := false
		for _, prefix := range []string{"NIX_", "HOST_PATH=", "GITHUB_", "ACTIONS_", "RUNNER_", "JAVA_HOME", "ANDROID_", "XCODE_", "HOMEBREW_"} {
			noise = noise || bytes.HasPrefix(line, []byte(prefix))
		}
		if !noise {
			kept = append(kept, line)
		}
	}
	return bytes.Join(kept, []byte("\n"))
}
