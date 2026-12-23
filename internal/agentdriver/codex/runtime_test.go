package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/regb/workitem/agentdriver/drivertest"
	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/apitest"
)

// fakeCodex is the fake `codex` (internal/apitest/codexappserver).
func fakeCodex(t *testing.T) string {
	t.Helper()
	return apitest.Command(t, "./internal/apitest/codexappserver")
}

func TestHeadlessRuntimeConformance(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	config, _ := json.Marshal(Config{Executable: fakeCodex(t)})
	drivertest.RunRuntime(t, drivertest.RuntimeSuite{Driver: Name, Mode: protocol.ModeHeadless, Config: config, Skills: []protocol.Skill{{Name: "wi", Files: []protocol.SkillFile{{Path: "SKILL.md", Data: []byte("skill")}}}}, Launch: func(ctx context.Context, r protocol.LaunchRequest, reply func(protocol.Ready) error) error {
		c, err := parseConfig(r.Config)
		if err != nil {
			return err
		}
		return launch(ctx, r, c, reply)
	}})
}

// harness runs one runtime against the fake app-server.
type harness struct {
	t       *testing.T
	request protocol.LaunchRequest
	ready   protocol.Ready
	done    chan error
	ended   chan struct{}
	mu      sync.Mutex
	events  []protocol.RuntimeEvent
	next    int
	cancel  context.CancelFunc
}

func socketDir(t *testing.T) string {
	dir, err := os.MkdirTemp("/tmp", "wi-codex-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func startRuntime(t *testing.T, config Config, locator string, env map[string]string, configure func(*protocol.LaunchRequest)) *harness {
	t.Helper()
	dir := socketDir(t)
	h := &harness{t: t, done: make(chan error, 1), ended: make(chan struct{})}
	events, err := protocol.ListenEvents(filepath.Join(dir, "events.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { events.Close() })
	go func() {
		for request := range events.Requests() {
			request.Respond(nil)
			h.mu.Lock()
			h.events = append(h.events, request.Event)
			h.mu.Unlock()
		}
	}()
	raw, _ := json.Marshal(config)
	cwd := t.TempDir()
	h.request = protocol.LaunchRequest{ProtocolVersion: protocol.Version, Driver: Name, Agent: "codex", Config: raw, Environment: env,
		Runtime:      protocol.Runtime{ID: fmt.Sprintf("rt-%d", time.Now().UnixNano()), WorkItemID: "01KZYHGDCECSFS4BJ2SNTQP49V", Mode: protocol.ModeHeadless, CWD: cwd, ControlSocketPath: filepath.Join(dir, "control.sock"), EventSocketPath: filepath.Join(dir, "events.sock")},
		Conversation: protocol.Conversation{ID: "conversation", Locator: locator, Format: rolloutFormat}}
	if configure != nil {
		configure(&h.request)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	ready := make(chan protocol.Ready, 1)
	go func() {
		h.done <- launch(ctx, h.request, config, func(r protocol.Ready) error { ready <- r; return nil })
		close(h.ended)
	}()
	select {
	case h.ready = <-ready:
	case err := <-h.done:
		t.Fatalf("runtime ended before ready: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("no ready")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.ended:
		case <-time.After(10 * time.Second):
		}
	})
	return h
}

var commandSequence int

func (h *harness) command(kind, message string, change func(*protocol.ControlCommand)) error {
	commandSequence++
	c := protocol.ControlCommand{ProtocolVersion: protocol.RuntimeVersion, ID: fmt.Sprintf("cmd-%d", commandSequence), RequestID: fmt.Sprintf("req-%d", commandSequence), RuntimeID: h.request.Runtime.ID, WorkItemID: h.request.Runtime.WorkItemID, Type: kind, Message: message, CreatedAt: time.Now()}
	if change != nil {
		change(&c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return protocol.SubmitControl(ctx, h.request.Runtime.ControlSocketPath, c)
}

func (h *harness) must(kind, message string, change func(*protocol.ControlCommand)) {
	h.t.Helper()
	if err := h.command(kind, message, change); err != nil {
		h.t.Fatalf("%s %q: %v", kind, message, err)
	}
}

// wait returns the next event, after those already waited for, that
// matches.
func (h *harness) wait(match func(protocol.RuntimeEvent) bool) protocol.RuntimeEvent {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		for i := h.next; i < len(h.events); i++ {
			if match(h.events[i]) {
				h.next = i + 1
				e := h.events[i]
				h.mu.Unlock()
				return e
			}
		}
		h.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	types := []string{}
	for _, e := range h.events[h.next:] {
		types = append(types, e.Type+"/"+e.ReasonCode)
	}
	h.t.Fatalf("no matching event; since the last: %v", types)
	return protocol.RuntimeEvent{}
}

// find returns the latest event that matches, of all, waiting for one: an
// event may arrive after the answer to the command that caused it.
func (h *harness) find(match func(protocol.RuntimeEvent) bool) protocol.RuntimeEvent {
	h.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		h.mu.Lock()
		for i := len(h.events) - 1; i >= 0; i-- {
			if match(h.events[i]) {
				defer h.mu.Unlock()
				return h.events[i]
			}
		}
		h.mu.Unlock()
		if time.Now().After(deadline) {
			h.t.Fatal("no such event")
		}
	}
}

func settled(e protocol.RuntimeEvent) bool { return e.Type == protocol.EventAgentSettled }

func (h *harness) history() []protocol.HistoryMessage {
	h.t.Helper()
	page, err := historyPage(h.request.Conversation.Locator, "", historyLimit)
	if err != nil {
		h.t.Fatal(err)
	}
	return page.Messages
}

func (h *harness) last() string {
	messages := h.history()
	if len(messages) == 0 {
		return ""
	}
	return summary(messages[len(messages)-1])
}

func (h *harness) content() protocol.Content {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	content, err := protocol.ReadContent(ctx, protocol.ContentSocketPath(h.request.Runtime.ControlSocketPath), h.request.Runtime.ID, h.request.Runtime.WorkItemID)
	if err != nil {
		h.t.Fatal(err)
	}
	return content
}

func (h *harness) shutdown() {
	h.t.Helper()
	h.must(protocol.CommandShutdown, "", func(c *protocol.ControlCommand) { c.RequireIdle = true })
	select {
	case err := <-h.done:
		if err != nil {
			h.t.Fatalf("shutdown: %v", err)
		}
	case <-time.After(10 * time.Second):
		h.t.Fatal("runtime did not stop")
	}
}

func TestHeadlessRuntime(t *testing.T) {
	account := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("CODEX_FAKE_LOG", log)
	locator := filepath.Join(t.TempDir(), "conversation", locatorName)
	config := Config{Executable: fakeCodex(t), Sandbox: defaultSandbox, Approval: defaultApprove}
	h := startRuntime(t, config, locator, map[string]string{homeVariable: account}, func(r *protocol.LaunchRequest) {
		r.AppendSystemPrompt = "Be brief."
		r.Skills = []protocol.Skill{{Name: "wi", Files: []protocol.SkillFile{{Path: "SKILL.md", Data: []byte("skill")}}}}
	})
	caps := h.ready.Capabilities
	if !caps.Headless || caps.Control != protocol.ControlStructured || !caps.Steering || !caps.Answer || !caps.BundledSkills || len(caps.Settings) != 2 {
		t.Fatalf("capabilities: %+v", caps)
	}
	h.wait(func(e protocol.RuntimeEvent) bool { return e.Type == protocol.EventRuntimeReady })

	// A prompt: its reply in order, linked to the prompt's sender.
	h.must(protocol.CommandPrompt, "hello", nil)
	h.wait(settled)
	if got := h.last(); got != "assistant: thought:Thinking about it. | tool:exec_command(cat file)=file contents/completed | Echo: hello" {
		t.Fatalf("reply: %s", got)
	}
	saved := h.find(func(e protocol.RuntimeEvent) bool { return e.Type == protocol.EventPromptSaved })
	messages := h.history()
	if len(saved.NativeIDs) != 1 || saved.NativeIDs[0] != messages[len(messages)-2].ID {
		t.Fatalf("prompt link %v, history %v", saved.NativeIDs, messages[len(messages)-2].ID)
	}

	// wi's instructions and skills reach Codex.
	h.must(protocol.CommandPrompt, "system", nil)
	h.wait(settled)
	if got := h.last(); got != "assistant: System: Be brief.\nSkills: wi" {
		t.Fatalf("system: %s", got)
	}

	// Model and reasoning change from the next turn, mapped onto the
	// model's efforts.
	h.must(protocol.CommandSet, "", func(c *protocol.ControlCommand) {
		c.Setting = &protocol.Setting{Name: protocol.SettingModel, Value: "gpt-deep"}
	})
	h.must(protocol.CommandSet, "", func(c *protocol.ControlCommand) {
		c.Setting = &protocol.Setting{Name: protocol.SettingReasoning, Value: "minimal"}
	})
	changed := h.find(func(e protocol.RuntimeEvent) bool {
		return e.Type == protocol.EventSettingsChanged && e.Settings[protocol.SettingReasoning] != ""
	})
	if changed.Settings[protocol.SettingReasoning] != "low" {
		t.Fatalf("reasoning: %v", changed.Settings)
	}
	h.must(protocol.CommandPrompt, "model", nil)
	h.wait(settled)
	if got := h.last(); got != "assistant: Model: gpt-deep low" {
		t.Fatalf("model: %s", got)
	}

	// A steering message joins the running turn; history keeps the order.
	h.must(protocol.CommandPrompt, "hold on", nil)
	h.wait(func(e protocol.RuntimeEvent) bool { return e.Type == protocol.EventAgentStarted })
	waitText(t, h, "Working on it.")
	// A prompt is refused meanwhile, and taken when sent again after it.
	refused := func(c *protocol.ControlCommand) { c.ID, c.RequestID = "refused", "refused" }
	if err := h.command(protocol.CommandPrompt, "model", refused); !errors.Is(err, protocol.ErrNotIdle) {
		t.Fatalf("a prompt during a turn: %v", err)
	}
	h.must(protocol.CommandSteer, "steered", nil)
	h.wait(settled)
	messages = h.history()
	got := []string{}
	for _, m := range messages[len(messages)-4:] {
		got = append(got, summary(m))
	}
	if strings.Join(got, "\n") != "user: hold on\nassistant: Working on it.\nuser: steered\nassistant: Echo: steered" {
		t.Fatalf("steered turn:\n%s", strings.Join(got, "\n"))
	}
	h.must(protocol.CommandPrompt, "model", refused)
	waitHistory(t, h, func(messages []protocol.HistoryMessage) bool {
		return summary(messages[len(messages)-1]) == "assistant: Model: gpt-deep low"
	})
	h.drain()

	// A question waits for the operator; a follow-up waits for the turn.
	h.must(protocol.CommandPrompt, "ask", nil)
	var asked protocol.Content
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if asked = h.content(); asked.Question != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no question")
		}
	}
	if !strings.Contains(asked.Question.Input, "Which color?") || !strings.Contains(asked.Question.Input, "Green") {
		t.Fatalf("question: %+v", asked.Question)
	}
	h.must(protocol.CommandFollowUp, "next", nil)
	h.find(func(e protocol.RuntimeEvent) bool { return e.Type == protocol.EventQueueChanged })
	if err := h.command(protocol.CommandAnswer, "", func(c *protocol.ControlCommand) {
		c.ToolCallID, c.Answers = asked.Question.ID, map[string]string{"Which color?": "Blue", "What name?": "x"}
	}); err == nil {
		t.Fatal("answer outside the choices accepted")
	}
	answer := func(c *protocol.ControlCommand) {
		c.ToolCallID, c.Answers = asked.Question.ID, map[string]string{"Which color?": "green", "What name?": "Bob"}
	}
	h.must(protocol.CommandAnswer, "", answer)
	// The answer ends the question's turn, and the queued follow-up runs
	// after it. Wait on the history, not a count of settled events: a turn
	// that was steered may report settling more than once.
	const followed = "assistant: thought:Thinking about it. | tool:exec_command(cat file)=file contents/completed | Echo: next"
	waitHistory(t, h, func(messages []protocol.HistoryMessage) bool {
		return len(messages) >= 3 && summary(messages[len(messages)-3]) == "assistant: Chose: Green Bob" && summary(messages[len(messages)-1]) == followed
	})
	h.drain()
	// Answering again is harmless.
	h.must(protocol.CommandAnswer, "", answer)
	time.Sleep(100 * time.Millisecond)
	if got := h.last(); got != followed {
		t.Fatalf("follow-up: %s", got)
	}
	h.drain()

	// Stop ends the turn as aborted; a pending question goes with it.
	h.must(protocol.CommandPrompt, "hold again", nil)
	waitText(t, h, "Working on it.")
	h.must(protocol.CommandAbort, "", nil)
	if e := h.wait(settled); e.Failed {
		t.Fatalf("aborted turn failed: %+v", e)
	}
	if got := h.last(); got != "assistant aborted: Working on it." {
		t.Fatalf("aborted: %s", got)
	}
	h.must(protocol.CommandPrompt, "ask", nil)
	for deadline := time.Now().Add(10 * time.Second); h.content().Question == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no question")
		}
	}
	h.must(protocol.CommandAbort, "", nil)
	h.wait(settled)
	if h.content().Question != nil {
		t.Fatal("question survived the abort")
	}

	// A usage limit names Codex and when it resets.
	h.must(protocol.CommandPrompt, "quota", nil)
	if e := h.wait(settled); !e.Failed || e.ReasonCode != reasonUsageLimit || e.UsageProvider != "codex" {
		t.Fatalf("usage limit: %+v", e)
	}
	messages = h.history()
	if m := messages[len(messages)-1]; !m.Error || m.UsageProvider != "codex" || m.UsageResetsAt == "" {
		t.Fatalf("usage limit in history: %+v", m)
	}
	// An authentication failure is the agent's login's.
	h.must(protocol.CommandPrompt, "auth", nil)
	if e := h.wait(settled); !e.Failed || e.ReasonCode != reasonAuthFailed {
		t.Fatalf("auth: %+v", e)
	}

	// Images reach Codex as data URLs.
	h.must(protocol.CommandPrompt, "look", func(c *protocol.ControlCommand) {
		c.Images = []protocol.ImageContent{{MIMEType: "image/png", Data: "iVBORw0KGgo="}}
	})
	h.wait(settled)
	if got := h.last(); !strings.HasSuffix(got, "Echo: look [image]") {
		t.Fatalf("image: %s", got)
	}

	before := len(h.history())
	h.shutdown()

	// A new runtime resumes the thread from the locator; history goes on.
	h = startRuntime(t, config, locator, map[string]string{homeVariable: account}, nil)
	h.must(protocol.CommandPrompt, "after restart", nil)
	h.wait(settled)
	if after := h.history(); len(after) != before+2 || !strings.HasSuffix(summary(after[len(after)-1]), "Echo: after restart") {
		t.Fatalf("history across restart: %d then %d: %s", before, len(after), summary(after[len(after)-1]))
	}
	calls, _ := os.ReadFile(log)
	if strings.Count(string(calls), "thread/start ") != 1 || strings.Count(string(calls), "thread/resume ") != 1 || !strings.Contains(string(calls), `"effort":"low"`) || !strings.Contains(string(calls), `"model":"gpt-deep"`) {
		t.Fatalf("calls:\n%s", calls)
	}
	h.shutdown()
	// The account's home holds what it held: nothing of the runtimes.
	if entries, _ := os.ReadDir(account); len(entries) != 0 {
		t.Fatalf("account home written: %v", entries)
	}
}

// waitText waits for the live reply to show text.
// waitHistory waits until the conversation's history satisfies done.
func waitHistory(t *testing.T, h *harness, done func([]protocol.HistoryMessage) bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(h.history()); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("history never reached the expected state; last: %s", h.last())
		}
	}
}

// drain skips the events seen so far, so that a later wait sees only new
// ones.
func (h *harness) drain() {
	h.mu.Lock()
	h.next = len(h.events)
	h.mu.Unlock()
}

func waitText(t *testing.T, h *harness, text string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(h.content().Text(), text); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("live content lacks %q: %q", text, h.content().Text())
		}
	}
}

func TestAPIKeyAccountsLogCodexIn(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("CODEX_FAKE_LOG", log)
	locator := filepath.Join(t.TempDir(), "conversation", locatorName)
	h := startRuntime(t, Config{Executable: fakeCodex(t), Sandbox: defaultSandbox, Approval: defaultApprove}, locator, map[string]string{homeVariable: t.TempDir(), apiKeyVariable: "sk-test-key"}, nil)
	h.shutdown()
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), `account/login/start {"apiKey":"sk-test-key","type":"apiKey"}`) {
		t.Fatalf("calls:\n%s", calls)
	}
}

func TestACrashFailsTheRuntime(t *testing.T) {
	locator := filepath.Join(t.TempDir(), "conversation", locatorName)
	h := startRuntime(t, Config{Executable: fakeCodex(t), Sandbox: defaultSandbox, Approval: defaultApprove}, locator, nil, nil)
	h.must(protocol.CommandPrompt, "crash", nil)
	h.wait(func(e protocol.RuntimeEvent) bool { return e.Type == protocol.EventRuntimeFailed })
	select {
	case err := <-h.done:
		if err == nil || !strings.Contains(err.Error(), "crashed on purpose") {
			t.Fatalf("crash: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runtime did not end")
	}
}

func TestOldCodexIsRefused(t *testing.T) {
	t.Setenv("CODEX_FAKE_VERSION", "0.160.0")
	dir := socketDir(t)
	raw, _ := json.Marshal(Config{Executable: fakeCodex(t)})
	request := protocol.LaunchRequest{ProtocolVersion: protocol.Version, Driver: Name, Config: raw, Runtime: protocol.Runtime{ID: "rt", WorkItemID: "item", Mode: protocol.ModeHeadless, CWD: dir, ControlSocketPath: filepath.Join(dir, "c.sock"), EventSocketPath: filepath.Join(dir, "e.sock")}, Conversation: protocol.Conversation{Locator: filepath.Join(dir, locatorName)}}
	var ready protocol.Ready
	c, _ := parseConfig(raw)
	err := launch(context.Background(), request, c, func(r protocol.Ready) error { ready = r; return nil })
	if err == nil || !strings.Contains(ready.Error, "older than") {
		t.Fatalf("old Codex: %v %q", err, ready.Error)
	}
}

func TestInvokeIsAOneShotExec(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("CODEX_FAKE_LOG", log)
	text, err := Invoke(context.Background(), Config{Executable: fakeCodex(t), Model: "gpt-fast", Reasoning: "high"}, protocol.ModelInvokeRequest{Instructions: "Answer briefly.", Prompt: "Title?"})
	if err != nil || text.Text != "Invoked: Answer briefly.\n\nTitle?" {
		t.Fatalf("%+v %v", text, err)
	}
	calls, _ := os.ReadFile(log)
	for _, want := range []string{`"--ephemeral"`, `"read-only"`, `"--model","gpt-fast"`, `"model_reasoning_effort=high"`} {
		if !strings.Contains(string(calls), want) {
			t.Fatalf("exec lacks %s: %s", want, calls)
		}
	}
}

func TestModelCatalogAsksTheAppServer(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	catalog, err := ModelCatalog(context.Background(), Config{Executable: fakeCodex(t)})
	if err != nil || len(catalog.Models) != 2 || catalog.Default != "gpt-fast" || strings.Join(catalog.Models[1].Levels, ",") != "low,medium,high,xhigh,max" {
		t.Fatalf("%+v %v", catalog, err)
	}
}
