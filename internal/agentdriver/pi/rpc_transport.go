package pi

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/nofollow"
)

const rpcReadyCommandID = "wi-runtime-ready"

// answerWait is how long the sender of a message waits for Pi to take or
// refuse it. Pi answers once it checked its model and login, which is soon
// unless an extension holds the message.
const answerWait = 2 * time.Second

type rpcOutput struct {
	Type       string            `json:"type"`
	ID         string            `json:"id,omitempty"`
	Command    string            `json:"command,omitempty"`
	Success    bool              `json:"success,omitempty"`
	Error      string            `json:"error,omitempty"`
	Data       json.RawMessage   `json:"data,omitempty"`
	RuntimeID  string            `json:"runtime_id,omitempty"`
	WorkItemID string            `json:"work_item_id,omitempty"`
	AgentState string            `json:"agent_state,omitempty"`
	LeafID     string            `json:"leaf_id,omitempty"`
	Readiness  string            `json:"readiness,omitempty"`
	Settings   map[string]string `json:"settings,omitempty"`
}

type queuedLiveEvent struct {
	event driverprotocol.RuntimeEvent
	ack   chan struct{}
}

type nativeRPCTransport struct {
	content             *driverprotocol.ContentServer
	spec                ExecSpec
	stdin               io.WriteCloser
	pending             map[string]agent.ControlCommand
	handled             map[string]bool
	lastAssistantFailed bool
	// lastFailureReason is the reason code of the last failed reply, such as
	// usage_limit, reported when the agent settles.
	lastFailureReason string
	// lastUsageProvider names whose quota a usage_limit failure ran out.
	lastUsageProvider string
	// unsaved are messages whose session entries are not yet known; Pi appends
	// an entry after dispatching its message_end.
	unsaved []unsavedMessage
	// prompts are submitted prompts with a request ID, oldest first, waiting
	// for the user message that carries them.
	prompts []submittedPrompt
	busy    bool
	work    map[string]bool // Submitted work, with true marking settlement before its response.
	// responses answer the control clients that wait for Pi's own answer.
	responses map[string]func(error)
	// overdue are submitted work Pi has not answered within answerWait.
	overdue          chan string
	shutdownPending  bool
	ready            bool
	stopping         bool
	currentRequestID string
	liveQueue        chan queuedLiveEvent
	liveContext      context.Context
	liveNonce        string
	liveSequence     uint64
	liveDisabled     atomic.Bool
}

func runNativeRPC(ctx context.Context, path string, args, env []string, spec ExecSpec) error {
	if strings.TrimSpace(spec.RuntimeID) == "" || strings.TrimSpace(spec.WorkItemID) == "" {
		return fmt.Errorf("native Pi RPC requires runtime and work-item IDs")
	}
	if strings.TrimSpace(spec.ControlSocketPath) == "" {
		return fmt.Errorf("native Pi RPC requires a control socket path")
	}
	if strings.TrimSpace(spec.EventSocketPath) == "" {
		return fmt.Errorf("native Pi headless mode requires an event socket path")
	}

	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = spec.CWD
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	// stderr keeps the end of what Pi reports, so a start that fails, such as
	// for want of a login, says why rather than only that Pi stopped.
	var stderr stderrTail
	var log *os.File
	if strings.TrimSpace(spec.LogPath) != "" {
		if err := os.MkdirAll(filepath.Dir(spec.LogPath), 0o700); err != nil {
			return err
		}
		log, err = nofollow.OpenLog(spec.LogPath)
		if err != nil {
			return err
		}
		defer log.Close()
		cmd.Stderr = io.MultiWriter(log, &stderr)
	} else {
		cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	nonceBytes := make([]byte, 12)
	_, _ = rand.Read(nonceBytes)
	transport := &nativeRPCTransport{
		spec:      spec,
		stdin:     stdin,
		pending:   map[string]agent.ControlCommand{},
		handled:   map[string]bool{},
		work:      map[string]bool{},
		responses: map[string]func(error){},
		overdue:   make(chan string, 64),
		liveNonce: hex.EncodeToString(nonceBytes),
	}
	content, err := driverprotocol.ListenContent(driverprotocol.ContentSocketPath(spec.ControlSocketPath), spec.RuntimeID, spec.WorkItemID, true)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("listen for Pi content: %w", err)
	}
	defer content.Close()
	content.Linked = func(requestID string, nativeIDs []string) {
		_ = transport.emit(agent.RuntimeEvent{Type: agent.EventPromptSaved, RequestID: requestID, NativeIDs: nativeIDs})
	}
	transport.content = content
	transport.liveQueue = make(chan queuedLiveEvent, 256)
	transport.liveContext = ctx
	go transport.runLiveSender(ctx)
	control, err := agent.ListenControlSocket(spec.ControlSocketPath)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("listen for Pi RPC control: %w", err)
	}
	defer control.Close()
	if err := transport.writeNativeCommand(map[string]any{"id": rpcReadyCommandID, "type": "get_commands"}); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}

	lines := make(chan []byte, 64)
	scanErr := make(chan error, 1)
	go scanRPCOutput(stdout, lines, scanErr, log)
	processDone := make(chan error, 1)
	go func() { processDone <- cmd.Wait() }()
	defer stdin.Close()
	var processExit error
	processExited := false
	waitingForReady := []agent.ControlSocketRequest{}
	defer func() {
		for _, request := range waitingForReady {
			request.Respond(notReady(&stderr))
		}
	}()

	for {
		// Consume output already written before process exit. A guarded shutdown
		// result must reach its control client before the socket is closed.
		if processExited && lines == nil {
			if transport.stopping && isExpectedProcessExit(processExit) {
				return nil
			}
			if !transport.ready && !transport.stopping {
				if processExit != nil {
					return fmt.Errorf("%w (%v)", notReady(&stderr), processExit)
				}
				return notReady(&stderr)
			}
			return processExit
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-processDone:
			processExit, processExited = err, true
			processDone = nil
		case err := <-scanErr:
			if err != nil && !(transport.stopping && errors.Is(err, os.ErrClosed)) {
				return fmt.Errorf("read Pi RPC output: %w", err)
			}
			scanErr = nil
		case line, ok := <-lines:
			if !ok {
				lines = nil
				continue
			}
			if err := transport.handleOutput(line); err != nil {
				return err
			}
			if transport.ready && len(waitingForReady) > 0 {
				for _, request := range waitingForReady {
					transport.handleControlRequest(request)
				}
				waitingForReady = nil
			}
		case id := <-transport.overdue:
			transport.handedOver(id)
		case request, ok := <-control.Requests():
			if !ok {
				continue
			}
			if !transport.ready && !transport.stopping && !transport.shutdownPending {
				if len(waitingForReady) >= 32 {
					request.Respond(fmt.Errorf("RPC runtime startup queue is full"))
				} else {
					waitingForReady = append(waitingForReady, request)
				}
				continue
			}
			transport.handleControlRequest(request)
		}
	}
}

// notReady says that Pi stopped before it was ready, with the last lines it
// wrote to its error output when it wrote any.
func notReady(stderr *stderrTail) error {
	if reason := stderr.Summary(); reason != "" {
		return fmt.Errorf("Pi stopped before becoming ready: %s", reason)
	}
	return fmt.Errorf("RPC runtime stopped before becoming ready")
}

// stderrTail keeps the last bytes written to it.
type stderrTail struct {
	mu   sync.Mutex
	tail []byte
}

const stderrTailSize = 4096

func (t *stderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tail = append(t.tail, p...)
	if extra := len(t.tail) - stderrTailSize; extra > 0 {
		t.tail = append(t.tail[:0], t.tail[extra:]...)
	}
	return len(p), nil
}

// Summary returns the last few non-empty lines, without terminal escapes,
// joined into one line of at most 600 characters.
func (t *stderrTail) Summary() string {
	t.mu.Lock()
	text := string(t.tail)
	t.mu.Unlock()
	text = ansiEscape.ReplaceAllString(text, "")
	lines := []string{}
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	summary := strings.Join(lines, " ")
	if runes := []rune(summary); len(runes) > 600 {
		summary = "…" + string(runes[len(runes)-599:])
	}
	return summary
}

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)`)

func (t *nativeRPCTransport) handleControlRequest(request agent.ControlSocketRequest) {
	if !t.ready || t.stopping || t.shutdownPending {
		request.Respond(fmt.Errorf("RPC runtime is not accepting commands"))
		return
	}
	err := t.sendCommand(request.Command)
	id := request.Command.ID
	_, waiting := t.pending[id]
	switch {
	case err == nil && request.Command.RequireIdle && request.Command.Type == agent.CommandShutdown:
		t.responses[id] = request.Respond
	case err == nil && waiting && isWork(request.Command.Type) && t.responses[id] == nil:
		t.responses[id] = request.Respond
		time.AfterFunc(answerWait, func() {
			select {
			case t.overdue <- id:
			case <-t.liveContext.Done():
			}
		})
	default:
		request.Respond(err)
	}
}

// isWork reports a command that gives the agent something to do.
func isWork(commandType string) bool {
	return commandType == agent.CommandPrompt || commandType == agent.CommandSteer || commandType == agent.CommandFollowUp
}

// handedOver answers the sender of a message Pi has had for answerWait
// without a word: Pi has it, and the agent counts as at work from here on.
// What Pi says of it later is still reported.
func (t *nativeRPCTransport) handedOver(id string) {
	respond := t.responses[id]
	if respond == nil {
		return
	}
	delete(t.responses, id)
	t.emitLiveConfirmed(agent.RuntimeEvent{Type: agent.EventCommandAccepted, RequestID: t.pending[id].RequestID, Timestamp: time.Now().UTC()})
	respond(nil)
}

// refusal is Pi's reason for refusing a message, without the pointers to its
// documentation that follow, and the reason code wi keeps.
func refusal(message string) (error, string) {
	message, _, _ = strings.Cut(strings.TrimSpace(message), "\n\n")
	if message == "" {
		message = "it gave no reason"
	}
	code := "native_command_rejected"
	for _, sign := range []string{"No API key found", "Authentication failed", "No model selected", "No models available"} {
		if strings.HasPrefix(message, sign) {
			code = "native_auth_failed"
		}
	}
	return fmt.Errorf("Pi refused the message: %s", message), code
}

func scanRPCOutput(stdout io.Reader, lines chan<- []byte, result chan<- error, log io.Writer) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 50*1024*1024)
	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		if log != nil {
			_, _ = fmt.Fprintf(log, "%s\n", line)
		}
		lines <- line
	}
	close(lines)
	result <- scanner.Err()
}

func (t *nativeRPCTransport) handleOutput(raw []byte) error {
	var output rpcOutput
	if err := json.Unmarshal(raw, &output); err != nil {
		return t.emit(agent.RuntimeEvent{Type: agent.EventRuntimeFailed, Error: "invalid native Pi RPC output: " + err.Error(), Backend: "pi", BackendEvent: append(json.RawMessage(nil), raw...)})
	}
	if output.Type == "wi_runtime_status" {
		if output.RuntimeID != t.spec.RuntimeID || output.WorkItemID != t.spec.WorkItemID || output.AgentState == "" || !driverprotocol.ValidAgentObservation(output.AgentState, output.LeafID, output.Readiness) {
			return fmt.Errorf("invalid native Pi state observation")
		}
		t.busy = output.AgentState == "active"
		if !t.busy {
			t.lastAssistantFailed = output.AgentState == "failed"
		}
		state, readiness := output.AgentState, output.Readiness
		// Host-submitted work may not have reached Pi yet. A snapshot taken
		// before that handoff cannot make an idle-only command admissible.
		for _, settled := range t.work {
			if !settled {
				state, readiness = "active", "busy"
				break
			}
		}
		// Readers follow the branch tip whatever the run state; a run still
		// held active for submitted work keeps its activity. The reply shown
		// stays until history has it.
		if t.content != nil {
			activity := ""
			switch state {
			case "idle":
				activity = "Idle"
			case "failed":
				activity = "Selected branch ended with failure"
			}
			t.content.SetBranch(output.LeafID, activity)
		}
		return t.emit(agent.RuntimeEvent{Type: agent.EventRuntimeStatus, AgentState: state, LeafID: output.LeafID, Readiness: readiness, Backend: "pi"})
	}
	if output.Type == "wi_runtime_settings" {
		if output.RuntimeID != t.spec.RuntimeID || output.WorkItemID != t.spec.WorkItemID || driverprotocol.ValidSettingValues(output.Settings) != nil {
			return fmt.Errorf("invalid native Pi settings report")
		}
		return t.emit(agent.RuntimeEvent{Type: agent.EventSettingsChanged, Settings: output.Settings, Backend: "pi"})
	}
	if output.Type == "response" || output.Type == "wi_control_result" {
		if output.Type == "wi_control_result" && (output.RuntimeID != t.spec.RuntimeID || output.WorkItemID != t.spec.WorkItemID) {
			return fmt.Errorf("native idle-control result owner mismatch")
		}
		if output.ID == rpcReadyCommandID {
			if !output.Success {
				return fmt.Errorf("RPC initialization failed: %s", output.Error)
			}
			var commands struct {
				Commands []struct {
					Name string `json:"name"`
				} `json:"commands"`
			}
			if err := json.Unmarshal(output.Data, &commands); err != nil {
				return fmt.Errorf("read Pi control capabilities: %w", err)
			}
			found := false
			for _, command := range commands.Commands {
				if command.Name == "wi-control-idle" {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("Pi idle-only control extension is unavailable")
			}
			t.ready = true
			return t.emit(agent.RuntimeEvent{Type: agent.EventRuntimeReady, Backend: "pi", BackendEventType: output.Type, BackendEvent: append(json.RawMessage(nil), raw...), Data: decodeJSONObject(output.Data)})
		}
		command, ok := t.pending[output.ID]
		if !ok {
			return t.emit(t.nativeEvent("backend.response", output.Type, raw, ""))
		}
		guardedControl := command.RequireIdle && (command.Type == agent.CommandShutdown || command.Type == agent.CommandAbort)
		if guardedControl && output.Type == "response" && output.Success {
			// Native slash-command handling is not evidence that its guard succeeded.
			return nil
		}
		delete(t.pending, output.ID)
		var disposition struct {
			Disposition string `json:"disposition"`
		}
		_ = json.Unmarshal(output.Data, &disposition)
		if settled, exists := t.work[output.ID]; exists && (!output.Success || disposition.Disposition == "handled" || settled && !t.busy) {
			delete(t.work, output.ID)
		}
		if command.Type == agent.CommandShutdown && command.RequireIdle {
			t.shutdownPending = false
			t.stopping = output.Success
		}
		respond := t.responses[output.ID]
		delete(t.responses, output.ID)
		if respond != nil && !isWork(command.Type) {
			if output.Success {
				respond(nil)
			} else {
				respond(fmt.Errorf("idle-only shutdown refused: %s", output.Error))
			}
		}
		event := agent.RuntimeEvent{
			Type:             agent.EventCommandAccepted,
			CommandID:        command.ID,
			RequestID:        command.RequestID,
			Backend:          "pi",
			BackendEventType: output.Type,
			BackendEvent:     append(json.RawMessage(nil), raw...),
			Data:             map[string]any{"command_type": command.Type, "actor": command.Actor, "native_command": output.Command},
		}
		if !output.Success {
			event.Type = agent.EventCommandRejected
			event.Error = output.Error
			t.forgetPrompt(command.RequestID)
			if isWork(command.Type) {
				event.DeliveryState = "not_sent"
				_, event.ReasonCode = refusal(output.Error)
				// Pi never had it: it may be sent again under its ID.
				delete(t.handled, command.ID)
			}
		}
		if command.Type == agent.CommandAbort && output.Success {
			event.ReasonCode = agent.ReasonAbortAccepted
		}
		if command.Type == agent.CommandSet {
			event.ReasonCode = agent.ReasonSettingApplied
			if !output.Success {
				event.ReasonCode = agent.ReasonSettingRejected
			}
		}
		if err := t.emit(event); err != nil {
			return err
		}
		if isWork(command.Type) && output.Success && disposition.Disposition == "handled" && !t.busy && len(t.work) == 0 {
			// An extension dealt with it, such as its slash command: no turn
			// follows to settle what was accepted.
			if err := t.emit(agent.RuntimeEvent{Type: agent.EventAgentSettled, RequestID: command.RequestID, Outcome: "completed", Backend: "pi"}); err != nil {
				return err
			}
		}
		if respond != nil && isWork(command.Type) {
			// The daemon knows of the work, or its refusal, before the sender.
			if output.Success {
				respond(nil)
			} else {
				reason, _ := refusal(output.Error)
				respond(reason)
			}
		}
		if command.Type == agent.CommandShutdown && output.Success {
			return t.emit(agent.RuntimeEvent{Type: agent.EventRuntimeStopping, Backend: "pi"})
		}
		return nil
	}

	switch output.Type {
	case "agent_start", "turn_start":
		t.busy = true
		if output.Type == "agent_start" {
			t.lastAssistantFailed = false
			t.lastFailureReason, t.lastUsageProvider = "", ""
		}
	case "agent_settled":
		t.busy = false
		for id := range t.work {
			if _, pending := t.pending[id]; pending {
				t.work[id] = true
			} else {
				delete(t.work, id)
			}
		}
	}
	t.resolveSaved()
	if output.Type == "message_start" {
		if requestID := requestMarkerFromNativeEvent(raw); requestID != "" {
			t.currentRequestID = requestID
		}
	}
	event := t.nativeEvent(normalizedPiEventType(output.Type), output.Type, raw, t.currentRequestID)
	populateNormalizedPiEvent(&event, raw)
	if thought := thinkingDelta(event); thought != "" {
		t.content.Thought(thought)
	} else if updateKind(event) == "thinking_start" {
		// Models that keep their reasoning private still say they are thinking.
		t.content.SetActivity("Thinking")
	}
	if (output.Type == "message_end" || output.Type == "turn_end") && event.Role == "assistant" {
		message, _ := event.Data["message"].(map[string]any)
		reason, _ := message["stopReason"].(string)
		t.lastAssistantFailed = reason == "error"
		t.lastFailureReason, t.lastUsageProvider = "", ""
		if failure, _ := message["errorMessage"].(string); t.lastAssistantFailed && usageLimitError(failure) {
			provider, _ := message["provider"].(string)
			t.lastFailureReason, t.lastUsageProvider = "usage_limit", usageProvider(provider)
		}
		// A reply with only calls or reasoning is linked to its entry too.
		if timestamp, ok := message["timestamp"].(float64); ok && output.Type == "message_end" {
			t.unsaved = append(t.unsaved, unsavedMessage{role: "assistant", text: event.Text, timestamp: int64(timestamp), since: time.Now()})
		}
	}
	if output.Type == "message_end" && event.Role == "user" {
		t.matchPrompt(event)
	}
	if output.Type == "agent_settled" {
		event.Failed = t.lastAssistantFailed
		event.Outcome = "completed"
		if event.Failed {
			event.Outcome = "failed"
			event.ReasonCode, event.UsageProvider = t.lastFailureReason, t.lastUsageProvider
		}
	}
	if output.Type == "agent_settled" {
		defer func() { t.currentRequestID = "" }()
	}
	return t.emit(event)
}

func (t *nativeRPCTransport) nativeEvent(eventType, backendType string, raw []byte, requestID string) agent.RuntimeEvent {
	return agent.RuntimeEvent{
		Type:             eventType,
		RequestID:        requestID,
		Backend:          "pi",
		BackendEventType: backendType,
		BackendEvent:     append(json.RawMessage(nil), raw...),
	}
}

func (t *nativeRPCTransport) emit(event agent.RuntimeEvent) error {
	event.ProtocolVersion = agent.RuntimeProtocolVersion
	event.RuntimeID = t.spec.RuntimeID
	event.WorkItemID = t.spec.WorkItemID
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	t.ensureRuntimeEventID(&event)
	input, output := eventDataText(event.Data, "args"), eventDataText(event.Data, "partial_result")
	if event.Type == agent.EventToolCompleted {
		output = eventDataText(event.Data, "result")
	}
	failed, _ := event.Data["is_error"].(bool)
	// Only assistant messages are live text; Pi also starts and ends messages
	// for prompts and tool results, which must not reset the reply or its
	// parallel tool calls.
	if !(event.Type == agent.EventMessageCompleted || event.Type == "message.started") || event.Role == "assistant" {
		t.content.UpdateTool(event.Type, event.Text, event.ToolCallID, event.ToolName, input, output, failed || event.Error != "")
	}
	t.emitLiveConfirmed(event)
	return nil
}

func eventDataText(data map[string]any, key string) string {
	value, ok := data[key]
	if !ok {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return ""
	}
	return string(encoded)
}

func (t *nativeRPCTransport) emitLiveConfirmed(event agent.RuntimeEvent) {
	ack := make(chan struct{})
	if !t.queueLiveEvent(event, ack) {
		return
	}
	select {
	case <-ack:
	case <-t.liveContext.Done():
	case <-time.After(2500 * time.Millisecond):
	}
}

func (t *nativeRPCTransport) queueLiveEvent(event agent.RuntimeEvent, ack chan struct{}) bool {
	if t.liveDisabled.Load() || !retainedLiveEvent(event.Type) {
		return false
	}
	t.ensureRuntimeEventID(&event)
	semantic := driverprotocol.RuntimeEvent{ProtocolVersion: driverprotocol.RuntimeVersion, EventID: event.EventID, RuntimeID: t.spec.RuntimeID, WorkItemID: t.spec.WorkItemID, Type: event.Type, Timestamp: event.Timestamp, CommandID: event.CommandID, RequestID: event.RequestID, Role: event.Role, ToolName: event.ToolName, Outcome: event.Outcome, AgentState: event.AgentState, LeafID: event.LeafID, Readiness: event.Readiness, ReasonCode: event.ReasonCode, DeliveryState: event.DeliveryState, UsageProvider: event.UsageProvider, Settings: event.Settings, NativeIDs: event.NativeIDs, Failed: event.Failed || event.Type == agent.EventRuntimeFailed || event.Type == agent.EventCommandRejected}
	select {
	case t.liveQueue <- queuedLiveEvent{event: semantic, ack: ack}:
		return true
	case <-t.liveContext.Done():
		return false
	}
}

func (t *nativeRPCTransport) runLiveSender(ctx context.Context) {
	for {
		var queued queuedLiveEvent
		select {
		case <-ctx.Done():
			return
		case queued = <-t.liveQueue:
		}
		for {
			requestCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := driverprotocol.SubmitEvent(requestCtx, t.spec.EventSocketPath, queued.event)
			cancel()
			if err == nil {
				if queued.ack != nil {
					close(queued.ack)
				}
				break
			}
			var rejected *driverprotocol.EventRejectedError
			if errors.As(err, &rejected) && !rejected.Retryable {
				t.liveDisabled.Store(true)
				if queued.ack != nil {
					close(queued.ack)
				}
				fmt.Fprintf(os.Stderr, "wi rejected runtime event %s: %v\n", queued.event.Type, err)
				return
			}
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (t *nativeRPCTransport) ensureRuntimeEventID(event *agent.RuntimeEvent) {
	if event.EventID != "" {
		return
	}
	t.liveSequence++
	event.EventID = fmt.Sprintf("%s:%s:%d", t.spec.RuntimeID, t.liveNonce, t.liveSequence)
}

func retainedLiveEvent(eventType string) bool {
	switch eventType {
	case agent.EventRuntimeReady, agent.EventRuntimeStatus, agent.EventRuntimeStopping, agent.EventRuntimeFailed, agent.EventCommandAccepted, agent.EventCommandRejected,
		agent.EventAgentStarted, agent.EventAgentSettled, agent.EventTurnStarted, agent.EventTurnEnded, agent.EventMessageCompleted, agent.EventToolStarted, agent.EventToolCompleted, agent.EventSettingsChanged, agent.EventPromptSaved:
		return true
	default:
		return false
	}
}

func (t *nativeRPCTransport) sendCommand(command agent.ControlCommand) error {
	if command.ProtocolVersion != agent.RuntimeProtocolVersion {
		return fmt.Errorf("unsupported control protocol %d", command.ProtocolVersion)
	}
	if command.RuntimeID != t.spec.RuntimeID {
		return fmt.Errorf("control command targets runtime %s, expected %s", command.RuntimeID, t.spec.RuntimeID)
	}
	if command.WorkItemID != t.spec.WorkItemID {
		return fmt.Errorf("control command targets work item %s, expected %s", command.WorkItemID, t.spec.WorkItemID)
	}
	if strings.TrimSpace(command.ID) == "" {
		return fmt.Errorf("control command id is required")
	}
	if t.handled[command.ID] {
		return nil
	}
	if err := command.ValidateContent(); err != nil {
		return err
	}
	if command.RequireIdle && (t.busy || len(t.work) != 0) {
		return driverprotocol.NotIdle("agent became busy; operation refused without interrupting the turn")
	}
	t.handled[command.ID] = true
	if command.Type == agent.CommandShutdown && !command.RequireIdle {
		t.stopping = true
		if err := t.emit(agent.RuntimeEvent{Type: agent.EventCommandAccepted, CommandID: command.ID, RequestID: command.RequestID, Backend: "pi", Data: map[string]any{"command_type": command.Type, "actor": command.Actor}}); err != nil {
			return err
		}
		if err := t.emit(agent.RuntimeEvent{Type: agent.EventRuntimeStopping, Backend: "pi"}); err != nil {
			return err
		}
		return t.stdin.Close()
	}
	native := map[string]any{"id": command.ID, "type": command.Type}
	if len(command.Images) > 0 {
		images := make([]map[string]string, 0, len(command.Images))
		for _, image := range command.Images {
			images = append(images, map[string]string{"type": "image", "data": image.Data, "mimeType": image.MIMEType})
		}
		native["images"] = images
	}
	switch command.Type {
	case agent.CommandPrompt, agent.CommandSteer:
		// Core send defaults to after-turn delivery. Native Pi models that as a
		// prompt carrying streamingBehavior=steer: it starts immediately while
		// idle and joins the steering queue while busy.
		native["type"] = "prompt"
		native["message"] = command.Message
		native["streamingBehavior"] = "steer"
	case agent.CommandFollowUp:
		native["type"] = "follow_up"
		native["message"] = command.Message
	case agent.CommandAbort, agent.CommandShutdown:
		// Guarded shutdown is handled by the in-process extension below.
	case agent.CommandSet:
		setting, err := nativeSetting(*command.Setting)
		if err != nil {
			return t.emit(agent.RuntimeEvent{Type: agent.EventCommandRejected, CommandID: command.ID, RequestID: command.RequestID, Error: err.Error(), Backend: "pi"})
		}
		for key, value := range setting {
			native[key] = value
		}
	default:
		return t.emit(agent.RuntimeEvent{Type: agent.EventCommandRejected, CommandID: command.ID, RequestID: command.RequestID, Error: "unsupported runtime control command " + command.Type, Backend: "pi"})
	}
	if command.RequireIdle && (command.Type == agent.CommandShutdown || command.Type == agent.CommandAbort) {
		raw, err := json.Marshal(command)
		if err != nil {
			delete(t.handled, command.ID)
			return err
		}
		native = map[string]any{"id": command.ID, "type": "prompt", "message": "/wi-control-idle " + base64.StdEncoding.EncodeToString(raw)}
	}
	if command.RequireIdle && (command.Type == agent.CommandPrompt || command.Type == agent.CommandSteer || command.Type == agent.CommandFollowUp) {
		native["type"] = "prompt"
		delete(native, "streamingBehavior")
	}
	// Reserve work before acknowledging handoff. Native events can arrive later.
	if isWork(command.Type) {
		if t.work == nil {
			t.work = map[string]bool{}
		}
		t.work[command.ID] = false
	}
	t.pending[command.ID] = command
	if err := t.writeNativeCommand(native); err != nil {
		delete(t.pending, command.ID)
		delete(t.work, command.ID)
		delete(t.handled, command.ID)
		return err
	}
	if isWork(command.Type) && command.RequestID != "" {
		t.prompts = append(t.prompts, submittedPrompt{requestID: command.RequestID, text: strings.TrimSpace(command.Message)})
		if len(t.prompts) > 16 {
			t.prompts = t.prompts[1:]
		}
	}
	if command.Type == agent.CommandShutdown {
		t.shutdownPending = true
	}
	// Pi's response says whether it took the command. Work is published as
	// accepted then, or once Pi is overdue: published on its handoff, a
	// message Pi refuses would leave an idle agent busy.
	return nil
}

func (t *nativeRPCTransport) writeNativeCommand(command any) error {
	encoded, err := json.Marshal(command)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if _, err := t.stdin.Write(encoded); err != nil {
		return fmt.Errorf("write Pi RPC command: %w", err)
	}
	return nil
}

func normalizedPiEventType(eventType string) string {
	switch eventType {
	case "agent_start":
		return agent.EventAgentStarted
	case "agent_end":
		return "agent.ended"
	case "agent_settled":
		return agent.EventAgentSettled
	case "turn_start":
		return agent.EventTurnStarted
	case "turn_end":
		return agent.EventTurnEnded
	case "message_start":
		return "message.started"
	case "message_update":
		return agent.EventMessageDelta
	case "message_end":
		return agent.EventMessageCompleted
	case "tool_execution_start":
		return agent.EventToolStarted
	case "tool_execution_update":
		return agent.EventToolUpdated
	case "tool_execution_end":
		return agent.EventToolCompleted
	case "queue_update":
		return agent.EventQueueChanged
	case "extension_error":
		return agent.EventRuntimeFailed
	default:
		return "backend." + strings.ReplaceAll(eventType, "_", ".")
	}
}

func populateNormalizedPiEvent(event *agent.RuntimeEvent, raw []byte) {
	var value map[string]any
	if json.Unmarshal(raw, &value) != nil {
		return
	}
	if message, ok := value["message"].(map[string]any); ok {
		event.Role, _ = message["role"].(string)
		if event.Type == agent.EventMessageCompleted {
			event.Text = textFromNativeContent(message["content"])
			event.Data = map[string]any{"stop_reason": message["stopReason"], "message": message}
		}
	}
	if update, ok := value["assistantMessageEvent"].(map[string]any); ok {
		if updateType, _ := update["type"].(string); updateType == "text_delta" {
			event.Text, _ = update["delta"].(string)
		}
		event.Data = map[string]any{"assistant_message_event": update}
	}
	event.ToolCallID, _ = value["toolCallId"].(string)
	event.ToolName, _ = value["toolName"].(string)
	for source, destination := range map[string]string{
		"args": "args", "partialResult": "partial_result", "result": "result",
		"isError": "is_error", "steering": "steering", "followUp": "follow_up",
		"message": "message", "toolResults": "tool_results",
	} {
		if detail, ok := value[source]; ok {
			if event.Data == nil {
				event.Data = map[string]any{}
			}
			event.Data[destination] = detail
		}
	}
	if errText, _ := value["error"].(string); errText != "" {
		event.Error = errText
	}
}

func requestMarkerFromNativeEvent(raw []byte) string {
	var value map[string]any
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	message, _ := value["message"].(map[string]any)
	if role, _ := message["role"].(string); role != "user" {
		return ""
	}
	text := textFromNativeContent(message["content"])
	const prefix = "[wi request "
	start := strings.Index(text, prefix)
	if start < 0 {
		return ""
	}
	remaining := text[start+len(prefix):]
	end := strings.IndexByte(remaining, ']')
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(remaining[:end])
}

func textFromNativeContent(content any) string {
	if text, ok := content.(string); ok {
		return text
	}
	blocks, _ := content.([]any)
	parts := make([]string, 0, len(blocks))
	for _, rawBlock := range blocks {
		block, _ := rawBlock.(map[string]any)
		if blockType, _ := block["type"].(string); blockType == "text" {
			if text, _ := block["text"].(string); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func decodeJSONObject(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var value map[string]any
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return value
}

func isExpectedProcessExit(err error) bool {
	if err == nil {
		return true
	}
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 0
}

// nativeSetting maps a profile setting change onto Pi's RPC commands: a model
// is "provider/model" and a reasoning level becomes Pi's thinking level.
func nativeSetting(setting agent.Setting) (map[string]any, error) {
	switch setting.Name {
	case "model":
		provider, model, ok := strings.Cut(setting.Value, "/")
		if !ok || provider == "" || model == "" {
			return nil, fmt.Errorf("Pi model must be provider/model, got %q", setting.Value)
		}
		return map[string]any{"type": "set_model", "provider": provider, "modelId": model}, nil
	case "reasoning":
		if !validReasoningLevel(setting.Value) {
			return nil, fmt.Errorf("invalid Pi reasoning level %q", setting.Value)
		}
		return map[string]any{"type": "set_thinking_level", "level": setting.Value}, nil
	}
	return nil, fmt.Errorf("Pi cannot change %s while running", setting.Name)
}

type unsavedMessage struct {
	role, text, requestID string
	timestamp             int64
	since                 time.Time
}

// unsavedPatience bounds how long a message's session entry is looked for;
// Pi may create the session file only after the first reply.
const unsavedPatience = time.Minute

// forgetPrompt drops a prompt Pi refused, so a later prompt of the same text
// is not paired with it.
func (t *nativeRPCTransport) forgetPrompt(requestID string) {
	for i, prompt := range t.prompts {
		if requestID != "" && prompt.requestID == requestID {
			t.prompts = append(t.prompts[:i:i], t.prompts[i+1:]...)
			return
		}
	}
}

type submittedPrompt struct {
	requestID, text string
}

// matchPrompt pairs a saved user message with the oldest submitted prompt of
// the same text, so its sender can be told which entry holds it.
func (t *nativeRPCTransport) matchPrompt(event agent.RuntimeEvent) {
	message, _ := event.Data["message"].(map[string]any)
	timestamp, ok := message["timestamp"].(float64)
	if !ok {
		return
	}
	text := strings.TrimSpace(event.Text)
	for i, prompt := range t.prompts {
		if prompt.text == text {
			t.prompts = append(t.prompts[:i:i], t.prompts[i+1:]...)
			t.unsaved = append(t.unsaved, unsavedMessage{role: "user", requestID: prompt.requestID, timestamp: int64(timestamp), since: time.Now()})
			return
		}
	}
}

// resolveSaved finds the session entries of recent messages, which Pi has
// appended by the time it sends its next event, and reports them: an
// assistant message so readers can match its live text with history, a
// prompt so its sender can.
func (t *nativeRPCTransport) resolveSaved() {
	if len(t.unsaved) == 0 {
		return
	}
	if t.content == nil || t.spec.SessionPath == "" {
		t.unsaved = nil
		return
	}
	remaining := t.unsaved[:0]
	for _, pending := range t.unsaved {
		if id, found := sessionEntryID(t.spec.SessionPath, pending.role, pending.timestamp); found {
			if pending.role == "user" {
				t.content.PromptSaved(pending.requestID, []string{id})
			} else {
				t.content.MarkSaved(pending.text, []string{id})
			}
			continue
		}
		if time.Since(pending.since) < unsavedPatience {
			remaining = append(remaining, pending)
		}
	}
	t.unsaved = remaining
}

// updateKind names a message update's native type, such as text_delta.
func updateKind(event agent.RuntimeEvent) string {
	update, _ := event.Data["assistant_message_event"].(map[string]any)
	kind, _ := update["type"].(string)
	return kind
}

// thinkingDelta returns the reasoning a message update adds, if any.
func thinkingDelta(event agent.RuntimeEvent) string {
	if updateKind(event) != "thinking_delta" {
		return ""
	}
	update, _ := event.Data["assistant_message_event"].(map[string]any)
	delta, _ := update["delta"].(string)
	return delta
}
