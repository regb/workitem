package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agentdriver/acp"
	"github.com/regb/workitem/internal/agentdriver/codex/websocket"
	"github.com/regb/workitem/internal/nofollow"
)

const (
	// maxQueue bounds queued follow-ups.
	maxQueue = 32
	// callTimeout bounds a request the app-server answers at once.
	callTimeout = 30 * time.Second
	// stopGrace is how long Codex gets to exit after its input closes.
	stopGrace = 3 * time.Second
	// listenTimeout bounds how long Codex takes to listen on its socket.
	listenTimeout = protocol.StartTimeout
	// materializeNote is the developer message that makes a new thread's
	// rollout exist before its first turn, so a later runtime can resume it.
	materializeNote = "wi session started."
)

// launch runs Codex for one runtime until it stops.
func launch(ctx context.Context, r protocol.LaunchRequest, c Config, reply func(protocol.Ready) error) error {
	replied := false
	fail := func(err error) error {
		if !replied {
			replied = true
			_ = reply(protocol.Ready{ProtocolVersion: protocol.Version, Error: err.Error()})
		}
		return err
	}
	tui := r.Runtime.Mode == protocol.ModeTUI
	if r.Runtime.Mode != protocol.ModeHeadless && !tui {
		return fail(fmt.Errorf("unsupported Codex runtime mode %q", r.Runtime.Mode))
	}
	if !filepath.IsAbs(r.Runtime.CWD) || !filepath.IsAbs(r.Conversation.Locator) {
		return fail(fmt.Errorf("Codex requires absolute workspace and conversation paths"))
	}
	env := map[string]string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	for key, value := range r.Environment {
		env[key] = value
	}
	executable, err := exec.LookPath(c.Executable)
	if err != nil {
		return fail(err)
	}
	rt := &runtime{request: r, config: c, seen: map[string]error{}, reported: map[string]string{}, log: os.Stderr}
	if tui {
		// The pane is the TUI's: Codex's output and wi's notes go to the
		// runtime's log.
		log, err := openRuntimeLog(r)
		if err != nil {
			return fail(err)
		}
		defer log.Close()
		rt.log = log
	}
	rt.home, err = makeOverlay(homeOptions{Environment: env, CWD: r.Runtime.CWD, Trusted: r.ProjectTrusted, Skills: r.Skills, TUI: tui})
	if err != nil {
		return fail(fmt.Errorf("prepare the Codex home: %w", err))
	}
	defer rt.home.remove()
	// The locator gets every line Codex wrote, whatever ends the runtime.
	defer func() {
		if err := rt.mirror.close(); err != nil {
			fmt.Fprintf(rt.log, "wi: save the Codex conversation: %v\n", err)
		}
		rt.syncThreads(true)
	}()
	codexEnv := codexEnvironment(env, rt.home.Home)
	version, err := cliVersion(ctx, executable, codexEnv)
	if err != nil {
		return fail(err)
	}
	if err := checkVersion(version); err != nil {
		return fail(err)
	}
	if compareVersions(version, testedVersion) > 0 {
		fmt.Fprintf(rt.log, "wi: Codex %s is newer than %s, the latest version wi was tested with\n", version, testedVersion)
	}
	if rt.control, err = protocol.ListenControl(r.Runtime.ControlSocketPath); err != nil {
		return fail(err)
	}
	defer rt.control.Close()
	if rt.content, err = protocol.ListenContent(protocol.ContentSocketPath(r.Runtime.ControlSocketPath), r.Runtime.ID, r.Runtime.WorkItemID, true); err != nil {
		return fail(err)
	}
	defer rt.content.Close()
	rt.emitFn = eventEmitter(ctx, r)
	rt.content.Linked = func(requestID string, nativeIDs []string) {
		rt.emit(protocol.RuntimeEvent{Type: protocol.EventPromptSaved, RequestID: requestID, NativeIDs: nativeIDs})
	}
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventRuntimeStatus, Readiness: "starting", ReasonCode: "headless_initializing"})

	args := []string{"app-server"}
	for _, override := range c.Overrides {
		args = append(args, "-c", override)
	}
	// In a terminal, the app server listens on a socket that both wi and
	// Codex's TUI join; Codex keeps the socket short behind a link.
	socket := filepath.Join(filepath.Dir(r.Runtime.ControlSocketPath), "codex.sock")
	if tui {
		_ = os.Remove(socket)
		args = append(args, "--listen", "unix://"+socket)
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = r.Runtime.CWD
	cmd.Env = codexEnv
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fail(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fail(err)
	}
	rt.stderr = &tail{out: func(p []byte) { _, _ = rt.log.Write(p) }}
	cmd.Stderr = rt.stderr
	if tui {
		// Only a socket client speaks the protocol; standard output is
		// diagnostics, kept with them.
		stdout.Close()
		cmd.Stdout = rt.stderr
	}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	// exited is closed when Codex exits, waitErr then says how.
	exited := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(exited) }()
	stop := func() {
		_ = stdin.Close()
		if tui {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
		select {
		case <-exited:
		case <-time.After(stopGrace):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-exited
		}
	}
	defer func() {
		stop()
		_ = rt.mirror.sync()
	}()
	if tui {
		ws, err := dialAppServer(ctx, socket, exited)
		if err != nil && env[slotIsolationVariable] == "process" {
			// Codex puts every socket it listens on under
			// /tmp/codex-daemon-UID, which a process sandbox denies.
			err = fmt.Errorf("%w; Codex's TUI listens under /tmp, outside a process sandbox's reach: start this agent headless", err)
		}
		if err != nil {
			if summary := rt.stderr.summary(); summary != "" {
				err = fmt.Errorf("%w\n%s", err, summary)
			}
			return fail(err)
		}
		defer ws.Close()
		rt.conn = acp.NewConn(ws, ws, 4096, nil)
	} else {
		rt.conn = acp.NewConn(stdout, stdin, 4096, nil)
	}
	ready, err := rt.start(ctx, version)
	if err != nil {
		if summary := rt.stderr.summary(); summary != "" {
			err = fmt.Errorf("%w\n%s", err, summary)
		}
		return fail(err)
	}
	ready.BackendPath = executable
	ready.Capabilities.Headless, ready.Capabilities.NativeTUI = !tui, tui
	replied = true
	if err := reply(ready); err != nil {
		return err
	}
	var tuiExited <-chan struct{}
	var tuiErr func() error
	if tui {
		view, err := startTUI(executable, rt.thread, socket, r.Runtime.CWD, codexEnv)
		if err != nil {
			rt.emit(protocol.RuntimeEvent{Type: protocol.EventRuntimeFailed, Failed: true, ReasonCode: "runtime_stopped"})
			return fmt.Errorf("start the Codex TUI: %w", err)
		}
		defer view.stop()
		tuiExited, tuiErr = view.exited, view.err
	}
	return rt.loop(ctx, exited, func() error { return waitErr }, tuiExited, tuiErr)
}

// openRuntimeLog opens the runtime's private log.
func openRuntimeLog(r protocol.LaunchRequest) (*os.File, error) {
	path := r.Runtime.LogPath
	if path == "" {
		path = filepath.Join(filepath.Dir(r.Runtime.ControlSocketPath), "runtime.log")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create the Codex runtime log directory: %w", err)
	}
	log, err := nofollow.OpenLog(path)
	if err != nil {
		return nil, fmt.Errorf("open the Codex runtime log: %w", err)
	}
	return log, nil
}

// dialAppServer joins the app server once it listens, through the link
// Codex puts at the socket's path, which keeps the real path short.
func dialAppServer(ctx context.Context, socket string, exited <-chan struct{}) (*websocket.Conn, error) {
	deadline := time.Now().Add(listenTimeout)
	for {
		if target, err := filepath.EvalSymlinks(socket); err == nil {
			dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			ws, err := websocket.Dial(dialCtx, target)
			cancel()
			if err == nil {
				return ws, nil
			}
		}
		select {
		case <-exited:
			return nil, fmt.Errorf("Codex exited before it listened on %s", socket)
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("Codex did not listen on %s", socket)
		}
	}
}

// tuiStdio is the terminal Codex's TUI runs in: the driver's own, which is
// the pane. Tests replace it.
var tuiStdio = func() (io.Reader, io.Writer, io.Writer) { return os.Stdin, os.Stdout, os.Stderr }

// terminalView is Codex's TUI, attached to the runtime's app server.
type terminalView struct {
	cmd    *exec.Cmd
	exited chan struct{}
	result error
}

func (v *terminalView) err() error { return v.result }

// startTUI runs `codex resume THREAD --remote` in the driver's terminal.
func startTUI(executable, thread, socket, cwd string, env []string) (*terminalView, error) {
	cmd := exec.Command(executable, "resume", thread, "--remote", "unix://"+socket, "-C", cwd)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tuiStdio()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	v := &terminalView{cmd: cmd, exited: make(chan struct{})}
	go func() { v.result = cmd.Wait(); close(v.exited) }()
	return v, nil
}

// stop ends the TUI when the runtime ends first.
func (v *terminalView) stop() {
	select {
	case <-v.exited:
		return
	default:
	}
	_ = v.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-v.exited:
	case <-time.After(stopGrace):
		_ = v.cmd.Process.Kill()
		<-v.exited
	}
}

func eventEmitter(ctx context.Context, r protocol.LaunchRequest) func(protocol.RuntimeEvent) {
	sequence := uint64(0)
	resend := protocol.NewStateResender(ctx, r.Runtime.EventSocketPath)
	return func(event protocol.RuntimeEvent) {
		sequence++
		if event.Type == protocol.EventAgentSettled {
			event.Outcome = "completed"
			if event.Failed {
				event.Outcome = "failed"
			}
		}
		event.ProtocolVersion = protocol.RuntimeVersion
		event.EventID = fmt.Sprintf("codex:%s:%d", r.Runtime.ID, sequence)
		event.RuntimeID = r.Runtime.ID
		event.WorkItemID = r.Runtime.WorkItemID
		event.Timestamp = time.Now().UTC()
		eventCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		resend.Sent(event, protocol.SubmitEvent(eventCtx, r.Runtime.EventSocketPath, event))
	}
}

// runtime is one running Codex thread. Its loop owns all state.
type runtime struct {
	request protocol.LaunchRequest
	config  Config
	conn    *acp.Conn
	home    *overlay
	mirror  *mirror
	threads *threads
	stderr  *tail
	// log is where Codex's output and wi's notes go: the driver's standard
	// error, or in a terminal the runtime's log.
	log     io.Writer
	control *protocol.ControlServer
	content *protocol.ContentServer
	emitFn  func(protocol.RuntimeEvent)

	thread   string
	turn     *turn
	queue    []protocol.ControlCommand
	seen     map[string]error
	question *question
	answered string
	status   string
	stopping bool

	// model and effort are the thread's settings as Codex reports them;
	// nextModel and nextEffort are changes wi asked for, sent with the
	// next turn, which Codex keeps for the turns after it.
	model, effort         string
	nextModel, nextEffort string
	reported              map[string]string
	efforts               map[string][]string
	limits                rateLimitSnapshot
	// prompts links the client message IDs of prompts and steers sent to
	// Codex to their senders' request IDs.
	prompts map[string]string
}

// turn is one Codex turn, from its start until it completes.
type turn struct {
	id                   string
	commandID, requestID string
	// parts are the reply in the order Codex wrote it: text, reasoning and
	// tool calls, since the turn started or was last steered.
	parts     []protocol.Part
	toolIndex map[string]int
	tools     int
	// segment counts the steering messages that split the reply.
	segment int
	// itemText is the text each agent message item wrote, to recover one
	// whose deltas were missed.
	itemText map[string]string
	failure  *wireError
	// steers are steering messages waiting for the turn's ID.
	steers []protocol.ControlCommand
}

func newTurn(id, commandID, requestID string) *turn {
	return &turn{id: id, commandID: commandID, requestID: requestID, toolIndex: map[string]int{}, itemText: map[string]string{}}
}

// write adds text to the reply: to the text part it ends with, or as a new
// part after reasoning or a call.
func (t *turn) write(text string) {
	if n := len(t.parts); n > 0 && t.parts[n-1].IsText() {
		t.parts[n-1].Text += text
		return
	}
	if text = strings.TrimLeft(text, "\n"); text != "" {
		t.parts = append(t.parts, protocol.TextPart(text))
	}
}

func (t *turn) think(text string) {
	if n := len(t.parts); n > 0 && t.parts[n-1].Thought != nil {
		t.parts[n-1].Thought.Text += text
		return
	}
	t.parts = append(t.parts, protocol.ThoughtPart(protocol.Thought{Text: text}))
}

func (t *turn) text() string { return protocol.PartsText(t.parts) }

// question is a request_user_input request Codex holds until answered.
type question struct {
	id      json.RawMessage
	itemID  string
	request requestUserInput
}

func (rt *runtime) emit(e protocol.RuntimeEvent) { rt.emitFn(e) }

// start initializes the app-server, logs it in with an API key when the
// account has one, and starts or resumes the conversation's thread.
func (rt *runtime) start(ctx context.Context, cliVersion string) (protocol.Ready, error) {
	startCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var init initializeResult
	if err := rt.conn.Call(startCtx, methodInitialize, map[string]any{
		"clientInfo":   map[string]string{"name": "wi", "title": "wi", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true, "optOutNotificationMethods": optOut},
	}, &init); err != nil {
		return protocol.Ready{}, fmt.Errorf("Codex did not initialize: %w", err)
	}
	if err := rt.conn.Notify(methodInitialized, nil); err != nil {
		return protocol.Ready{}, err
	}
	version := cliVersion
	if parseVersion(init.UserAgent) != nil {
		version = versionPattern.FindString(init.UserAgent)
	}
	if err := checkVersion(version); err != nil {
		return protocol.Ready{}, err
	}
	if rt.home.APIKey != "" {
		if err := rt.conn.Call(startCtx, methodLogin, map[string]string{"type": "apiKey", "apiKey": rt.home.APIKey}, nil); err != nil {
			return protocol.Ready{}, fmt.Errorf("Codex refused the account's API key: %w", err)
		}
	}
	effort := ""
	if rt.config.Reasoning != "" {
		effort = rt.codexEffort(startCtx, rt.config.Model, rt.config.Reasoning)
	}
	params := map[string]any{"cwd": rt.request.Runtime.CWD, "sandbox": rt.config.Sandbox, "approvalPolicy": rt.config.Approval}
	if rt.config.Model != "" {
		params["model"] = rt.config.Model
	}
	if effort != "" {
		params["config"] = map[string]any{"model_reasoning_effort": effort}
	}
	if text := strings.TrimSpace(rt.request.AppendSystemPrompt); text != "" {
		params["developerInstructions"] = text
	}
	locator := rt.request.Conversation.Locator
	dir := filepath.Dir(locator)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return protocol.Ready{}, err
	}
	binding, bound, err := readSidecar(dir)
	if err != nil {
		return protocol.Ready{}, err
	}
	if !bound {
		if err := unstarted(locator); err != nil {
			return protocol.Ready{}, err
		}
	}
	var result threadResult
	if bound {
		if rt.mirror, err = restoreRollout(locator, filepath.Join(rt.home.Home, filepath.FromSlash(binding.Rollout))); err != nil {
			return protocol.Ready{}, err
		}
		params["threadId"] = binding.ThreadID
		params["excludeTurns"] = true
		if err := rt.conn.Call(startCtx, methodThreadResume, params, &result); err != nil {
			return protocol.Ready{}, authHint(fmt.Errorf("Codex could not resume thread %s: %w", binding.ThreadID, err))
		}
		if result.Thread.ID != binding.ThreadID {
			return protocol.Ready{}, fmt.Errorf("Codex resumed thread %s for %s", result.Thread.ID, binding.ThreadID)
		}
	} else {
		if err := rt.conn.Call(startCtx, methodThreadStart, params, &result); err != nil {
			return protocol.Ready{}, authHint(fmt.Errorf("Codex could not start a thread: %w", err))
		}
		if !threadID.MatchString(result.Thread.ID) {
			return protocol.Ready{}, fmt.Errorf("Codex returned no thread")
		}
		// A thread's rollout exists only once something is recorded in it;
		// until then no other runtime could resume it.
		note := map[string]any{"type": "message", "role": "developer", "content": []map[string]string{{"type": "input_text", "text": materializeNote}}}
		if err := rt.conn.Call(startCtx, methodInjectItems, map[string]any{"threadId": result.Thread.ID, "items": []any{note}}, nil); err != nil {
			return protocol.Ready{}, fmt.Errorf("Codex did not record the new thread: %w", err)
		}
		relative, ok := sessionsRelative(result.Thread.Path, result.Thread.ID)
		if !ok {
			return protocol.Ready{}, fmt.Errorf("Codex wrote its rollout outside its home's sessions: %q", result.Thread.Path)
		}
		binding = sidecar{ThreadID: result.Thread.ID, Rollout: relative}
		if rt.mirror, err = newMirror(locator, filepath.Join(rt.home.Home, filepath.FromSlash(relative))); err != nil {
			return protocol.Ready{}, err
		}
		if err := rt.mirror.flush(); err != nil {
			return protocol.Ready{}, err
		}
		if err := writeSidecar(dir, binding); err != nil {
			return protocol.Ready{}, err
		}
	}
	rt.threads = newThreads(filepath.Join(rt.home.Home, "sessions"), filepath.Join(rt.home.Home, filepath.FromSlash(binding.Rollout)), dir)
	rt.thread = result.Thread.ID
	rt.model = result.Model
	if result.ReasoningEffort != nil {
		rt.effort = *result.ReasoningEffort
	}
	if len(rt.request.Skills) > 0 {
		if err := rt.conn.Call(startCtx, methodSkillsExtraRoots, map[string]any{"extraRoots": []string{rt.home.Skills}}, nil); err != nil {
			return protocol.Ready{}, fmt.Errorf("Codex did not take wi's skills: %w", err)
		}
	}
	rt.prompts = map[string]string{}
	rt.reportSettings()
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventRuntimeReady})
	rt.publishStatus()
	return protocol.Ready{ProtocolVersion: protocol.Version, BackendVersion: version, Capabilities: protocol.Capabilities{
		Headless: true, LiveContent: true, Streaming: true, IdleGuard: true, Prompt: true, Steering: true, FollowUp: true, Cancel: true,
		ImageInput: true, BundledSkills: true, Control: protocol.ControlStructured, Answer: true,
		Settings: []string{protocol.SettingModel, protocol.SettingReasoning},
	}}, nil
}

// sessionsRelative is a rollout's path relative to its Codex home, read
// from where Codex says it wrote it, which may appear resolved.
func sessionsRelative(path, thread string) (string, bool) {
	slash := filepath.ToSlash(path)
	i := strings.LastIndex(slash, "/sessions/")
	if i < 0 {
		return "", false
	}
	relative := slash[i+1:]
	s := sidecar{ThreadID: thread, Rollout: relative}
	return relative, s.valid()
}

// authHint explains a failure that comes from a missing login.
func authHint(err error) error {
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "auth") || strings.Contains(text, "login") || strings.Contains(text, "401") {
		return fmt.Errorf("%w (is Codex signed in? run codex login, or give the agent profile an account)", err)
	}
	return err
}

// loop serves controls and the agent until the runtime stops.
func (rt *runtime) loop(ctx context.Context, exited <-chan struct{}, exitErr func() error, tuiExited <-chan struct{}, tuiErr func() error) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			rt.syncMirror()
		case <-ctx.Done():
			return ctx.Err()
		case <-exited:
			if rt.stopping {
				return nil
			}
			return rt.exitFailure(exitErr())
		case <-tuiExited:
			// Leaving Codex's TUI ends the runtime, as leaving any agent's
			// does; a turn still running is interrupted first.
			if rt.stopping {
				return nil
			}
			rt.stopping = true
			rt.publishStatus()
			rt.shutdown(ctx)
			if err := tuiErr(); err != nil {
				rt.emit(protocol.RuntimeEvent{Type: protocol.EventRuntimeFailed, Failed: true, ReasonCode: "runtime_stopped"})
				return fmt.Errorf("the Codex TUI exited: %v", err)
			}
			return nil
		case <-rt.conn.Done():
			if rt.stopping {
				return nil
			}
			// The process usually exits with it: report that, with its
			// output, when it does.
			select {
			case <-exited:
				return rt.exitFailure(exitErr())
			case <-time.After(time.Second):
			}
			rt.emit(protocol.RuntimeEvent{Type: protocol.EventRuntimeFailed, Failed: true, ReasonCode: "headless_protocol_error"})
			return fmt.Errorf("Codex connection ended: %v", rt.conn.Err())
		case request := <-rt.control.Requests():
			c := request.Command
			if c.ProtocolVersion != protocol.RuntimeVersion || c.RuntimeID != rt.request.Runtime.ID || c.WorkItemID != rt.request.Runtime.WorkItemID {
				request.Respond(fmt.Errorf("runtime identity mismatch"))
				continue
			}
			err := rt.command(ctx, c)
			request.Respond(err)
			if c.Type == protocol.CommandShutdown && err == nil {
				rt.shutdown(ctx)
				return nil
			}
		case in, ok := <-rt.conn.Incoming():
			if ok {
				rt.incoming(ctx, in)
			}
		}
		rt.publishStatus()
	}
}

// exitFailure reports Codex's exit, with the end of what it wrote.
func (rt *runtime) exitFailure(err error) error {
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventRuntimeFailed, Failed: true, ReasonCode: "runtime_stopped"})
	if summary := rt.stderr.summary(); summary != "" {
		return fmt.Errorf("Codex exited: %v\n%s", err, summary)
	}
	return fmt.Errorf("Codex exited: %v", err)
}

// syncMirror copies what Codex wrote to the locator.
func (rt *runtime) syncMirror() {
	if err := rt.mirror.sync(); err != nil {
		fmt.Fprintf(rt.log, "wi: save the Codex conversation: %v\n", err)
	}
	rt.syncThreads(false)
}

// syncThreads copies the token usage of the child threads beside the
// locator.
func (rt *runtime) syncThreads(force bool) {
	if err := rt.threads.sync(force); err != nil {
		fmt.Fprintf(rt.log, "wi: save the usage of Codex child threads: %v\n", err)
	}
}

// shutdown interrupts a running turn, so that the rollout records its end.
func (rt *runtime) shutdown(ctx context.Context) {
	if rt.turn == nil || rt.turn.id == "" {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = rt.conn.Call(callCtx, methodTurnInterrupt, map[string]string{"threadId": rt.thread, "turnId": rt.turn.id}, nil)
}

// publishStatus reports the runtime's readiness when it changes.
func (rt *runtime) publishStatus() {
	readiness, reason := "ready", "headless_ready"
	switch {
	case rt.stopping:
		readiness, reason = "stopping", "runtime_stopping"
	case rt.question != nil:
		readiness, reason = "waiting_input", "question_pending"
	case rt.turn != nil:
		readiness, reason = "busy", "active_turn"
	}
	if key := readiness + ":" + reason; key != rt.status {
		rt.status = key
		rt.emit(protocol.RuntimeEvent{Type: protocol.EventRuntimeStatus, Readiness: readiness, ReasonCode: reason})
	}
}

// command applies one wi control once: a repeated command gets its first
// answer.
func (rt *runtime) command(ctx context.Context, c protocol.ControlCommand) error {
	if err := c.ValidateContent(); err != nil {
		return err
	}
	if c.ID == "" || len(c.ID) > 200 || len(c.RequestID) > 200 {
		return fmt.Errorf("bounded command identity required")
	}
	if err, ok := rt.seen[c.ID]; ok && c.Type != protocol.CommandShutdown {
		return err
	}
	if len(rt.seen) >= 1024 {
		return fmt.Errorf("Codex command deduplication capacity reached; restart the runtime")
	}
	err := rt.apply(ctx, c)
	// One refused for a running turn is sent again once the turn ends.
	if !errors.Is(err, protocol.ErrNotIdle) {
		rt.seen[c.ID] = err
	}
	return err
}

func (rt *runtime) apply(ctx context.Context, c protocol.ControlCommand) error {
	if rt.stopping {
		return fmt.Errorf("Codex is stopping")
	}
	switch c.Type {
	case protocol.CommandShutdown:
		if c.RequireIdle && (rt.turn != nil || rt.question != nil) {
			return protocol.NotIdle("Codex is busy")
		}
		rt.stopping = true
		rt.emit(protocol.RuntimeEvent{Type: protocol.EventRuntimeStopping})
		return nil
	case protocol.CommandAbort:
		return rt.abort(ctx, c)
	case protocol.CommandSet:
		return rt.set(ctx, c)
	case protocol.CommandAnswer:
		return rt.answer(c)
	case protocol.CommandPrompt, protocol.CommandSteer, protocol.CommandFollowUp:
	default:
		return fmt.Errorf("unsupported Codex control %q", c.Type)
	}
	if strings.TrimSpace(c.Message) == "" && len(c.Images) == 0 {
		return fmt.Errorf("text or images required")
	}
	busy := rt.turn != nil
	if c.RequireIdle && busy {
		return protocol.NotIdle("Codex is busy")
	}
	switch {
	case !busy:
		return rt.prompt(ctx, c)
	case c.Type == protocol.CommandFollowUp:
		return rt.enqueue(c)
	case c.Type == protocol.CommandSteer:
		return rt.steer(ctx, c)
	default:
		return protocol.NotIdle("Codex is busy; use steer or follow_up")
	}
}

func (rt *runtime) enqueue(c protocol.ControlCommand) error {
	if len(rt.queue) >= maxQueue {
		return fmt.Errorf("Codex follow-up queue is full")
	}
	rt.queue = append(rt.queue, c)
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventQueueChanged, CommandID: c.ID, RequestID: c.RequestID, DeliveryState: "queued"})
	return nil
}

// input is a message as Codex takes it: its text, and its images as files.
func (rt *runtime) input(c protocol.ControlCommand) ([]map[string]any, error) {
	items := []map[string]any{}
	if text := strings.TrimSpace(c.Message); text != "" {
		items = append(items, map[string]any{"type": "text", "text": text})
	}
	for _, image := range c.Images {
		items = append(items, map[string]any{"type": "image", "url": "data:" + image.MIMEType + ";base64," + image.Data})
	}
	return items, nil
}

// prompt starts a turn with a message.
func (rt *runtime) prompt(ctx context.Context, c protocol.ControlCommand) error {
	input, err := rt.input(c)
	if err != nil {
		return err
	}
	params := map[string]any{"threadId": rt.thread, "input": input, "clientUserMessageId": c.ID}
	if rt.nextModel != "" {
		params["model"] = rt.nextModel
	}
	if rt.nextEffort != "" {
		params["effort"] = rt.nextEffort
	}
	rt.prompts[c.ID] = c.RequestID
	rt.begin("", c.ID, c.RequestID)
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var result turnResult
	if err := rt.conn.Call(callCtx, methodTurnStart, params, &result); err != nil {
		delete(rt.prompts, c.ID)
		rt.turn = nil
		rt.content.SetActivity("Idle")
		return fmt.Errorf("Codex prompt delivery failed: %w", err)
	}
	rt.nextModel, rt.nextEffort = "", ""
	if rt.turn != nil && rt.turn.id == "" {
		rt.turn.id = result.Turn.ID
		rt.sendSteers(ctx)
	}
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventCommandAccepted, CommandID: c.ID, RequestID: c.RequestID, DeliveryState: "submitted"})
	return nil
}

// steer adds a message to the running turn. Codex refuses it when the turn
// cannot take one, as during a compaction or review, or has just ended:
// the message then waits for the next turn.
func (rt *runtime) steer(ctx context.Context, c protocol.ControlCommand) error {
	t := rt.turn
	if t.id == "" {
		t.steers = append(t.steers, c)
		rt.emit(protocol.RuntimeEvent{Type: protocol.EventQueueChanged, CommandID: c.ID, RequestID: c.RequestID, DeliveryState: "queued"})
		return nil
	}
	input, err := rt.input(c)
	if err != nil {
		return err
	}
	rt.prompts[c.ID] = c.RequestID
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err = rt.conn.Call(callCtx, methodTurnSteer, map[string]any{"threadId": rt.thread, "expectedTurnId": t.id, "input": input, "clientUserMessageId": c.ID}, nil)
	if err != nil {
		delete(rt.prompts, c.ID)
		if rpcError(err) != nil {
			return rt.enqueue(c)
		}
		return fmt.Errorf("Codex steer delivery failed: %w", err)
	}
	t.commandID, t.requestID = c.ID, c.RequestID
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventCommandAccepted, CommandID: c.ID, RequestID: c.RequestID, DeliveryState: "submitted"})
	return nil
}

// sendSteers delivers steering messages sent before the turn had an ID.
func (rt *runtime) sendSteers(ctx context.Context) {
	t := rt.turn
	if t == nil || t.id == "" || len(t.steers) == 0 {
		return
	}
	steers := t.steers
	t.steers = nil
	for _, c := range steers {
		if err := rt.steer(ctx, c); err != nil {
			rt.seen[c.ID] = err
			rt.emit(protocol.RuntimeEvent{Type: protocol.EventCommandRejected, CommandID: c.ID, RequestID: c.RequestID, Failed: true, ReasonCode: "delivery_failed"})
		}
	}
}

// begin opens a turn: for a prompt, or for one Codex started by itself or
// another client did.
func (rt *runtime) begin(id, commandID, requestID string) {
	rt.turn = newTurn(id, commandID, requestID)
	rt.content.StartMessage()
	rt.content.SetActivity("Working")
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventAgentStarted})
}

func (rt *runtime) abort(ctx context.Context, c protocol.ControlCommand) error {
	rt.queue = nil
	accepted := func() error {
		rt.emit(protocol.RuntimeEvent{Type: protocol.EventCommandAccepted, CommandID: c.ID, RequestID: c.RequestID, ReasonCode: protocol.ReasonAbortAccepted})
		return nil
	}
	if rt.turn == nil {
		return accepted()
	}
	rt.turn.steers = nil
	if rt.turn.id == "" {
		return fmt.Errorf("Codex has not started the turn yet; try again")
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	// Codex resolves a pending question itself when the turn ends.
	if err := rt.conn.Call(callCtx, methodTurnInterrupt, map[string]string{"threadId": rt.thread, "turnId": rt.turn.id}, nil); err != nil {
		if rpcError(err) == nil {
			return fmt.Errorf("Codex interrupt delivery failed: %w", err)
		}
		// The turn ended meanwhile.
	}
	if rt.question != nil {
		rt.dropQuestion()
	}
	return accepted()
}

// set changes the model or reasoning effort from the next turn on; Codex
// keeps a turn's settings for the turns after it.
func (rt *runtime) set(ctx context.Context, c protocol.ControlCommand) error {
	if c.Setting == nil {
		return fmt.Errorf("set needs a setting")
	}
	switch c.Setting.Name {
	case protocol.SettingModel:
		rt.nextModel = c.Setting.Value
	case protocol.SettingReasoning:
		model := rt.nextModel
		if model == "" {
			model = rt.model
		}
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		rt.nextEffort = rt.codexEffort(callCtx, model, c.Setting.Value)
	default:
		return fmt.Errorf("Codex has no %s setting", c.Setting.Name)
	}
	changed := map[string]string{}
	if rt.nextModel != "" && rt.reported[protocol.SettingModel] != rt.nextModel {
		changed[protocol.SettingModel] = rt.nextModel
		rt.reported[protocol.SettingModel] = rt.nextModel
	}
	if level := wiReasoning(rt.nextEffort); level != "" && rt.reported[protocol.SettingReasoning] != level {
		changed[protocol.SettingReasoning] = level
		rt.reported[protocol.SettingReasoning] = level
	}
	if len(changed) > 0 {
		rt.emit(protocol.RuntimeEvent{Type: protocol.EventSettingsChanged, Settings: changed})
	}
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventCommandAccepted, CommandID: c.ID, RequestID: c.RequestID, ReasonCode: protocol.ReasonSettingApplied})
	return nil
}

// reportSettings reports the model and reasoning level the thread runs
// with, when they changed.
func (rt *runtime) reportSettings() {
	current := map[string]string{}
	if rt.model != "" {
		current[protocol.SettingModel] = rt.model
	}
	if level := wiReasoning(rt.effort); level != "" {
		current[protocol.SettingReasoning] = level
	}
	changed := map[string]string{}
	for key, value := range current {
		if rt.reported[key] != value {
			changed[key] = value
			rt.reported[key] = value
		}
	}
	if len(changed) > 0 {
		rt.emit(protocol.RuntimeEvent{Type: protocol.EventSettingsChanged, Settings: changed})
	}
}

// settle ends the turn: its reply is saved in the rollout, and the next
// queued follow-up starts.
func (rt *runtime) settle(ctx context.Context, status string, turnError *wireError) {
	t := rt.turn
	if t == nil {
		return
	}
	rt.turn = nil
	// History holds the turn before wi hears it ended.
	if err := rt.mirror.flush(); err != nil {
		fmt.Fprintf(rt.log, "wi: save the Codex conversation: %v\n", err)
	}
	failure := turnError
	if failure == nil {
		failure = t.failure
	}
	failed, reason := status == "failed", ""
	if failed && failure != nil {
		reason = classify(failure.CodexErrorInfo, failure.Message)
	}
	if failed && failure != nil && t.text() == "" {
		t.write(strings.TrimSpace(failure.Message))
	}
	// History holds a reply for this turn when it wrote something, failed,
	// or was stopped; its ID is the one history gives it.
	var ids []string
	if len(t.parts) > 0 || status == "interrupted" || failed && failure != nil {
		ids = []string{assistantID(t.id, t.segment)}
	}
	rt.content.MarkSaved(t.text(), ids)
	rt.content.SetActivity("Idle")
	rt.content.Update(protocol.EventAgentSettled, "", "")
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventAgentSettled, Failed: failed, ReasonCode: reason, UsageProvider: reasonUsageProvider(reason), CommandID: t.commandID, RequestID: t.requestID})
	for len(t.steers) > 0 {
		rt.queue = append([]protocol.ControlCommand{t.steers[len(t.steers)-1]}, rt.queue...)
		t.steers = t.steers[:len(t.steers)-1]
	}
	if len(rt.queue) > 0 {
		next := rt.queue[0]
		rt.queue = rt.queue[1:]
		if err := rt.prompt(ctx, next); err != nil {
			rt.seen[next.ID] = err
			rt.emit(protocol.RuntimeEvent{Type: protocol.EventCommandRejected, CommandID: next.ID, RequestID: next.RequestID, Failed: true, ReasonCode: "delivery_failed"})
		}
	}
}

// saveSteered ends the reply written before a steering message, so live
// content and history keep their order: the work before the message, the
// message, the work after it. A call still running moves on with the
// turn.
func (rt *runtime) saveSteered() {
	t := rt.turn
	var done, running []protocol.Part
	for _, part := range t.parts {
		if part.Tool != nil && part.Tool.Status == "running" {
			running = append(running, part)
		} else {
			done = append(done, part)
		}
	}
	if len(done) == 0 {
		return
	}
	rt.content.MarkSaved(protocol.PartsText(done), []string{assistantID(t.id, t.segment)})
	t.segment++
	t.parts, t.toolIndex = nil, map[string]int{}
	rt.content.StartMessage()
	for _, part := range running {
		t.parts = append(t.parts, part)
		t.toolIndex[part.Tool.ID] = len(t.parts) - 1
		rt.content.UpdateTool(protocol.EventToolStarted, "", part.Tool.ID, part.Tool.Name, part.Tool.Input, part.Tool.Output, false)
	}
}
