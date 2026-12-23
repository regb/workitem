// Command codexappserver is a fake `codex` for tests: `--version`,
// `exec` (one-shot invocation), and `app-server`, which speaks the subset
// of Codex 0.177's app-server protocol the wi driver uses over standard
// input and output, and writes rollouts the way Codex does under
// $CODEX_HOME/sessions. Prompts script the turn:
//
//	hold     writes "Working on it." and waits for a steer or an interrupt
//	ask      asks a question (item/tool/requestUserInput) and echoes the answer
//	quota    fails with usageLimitExceeded, the 5-hour window exhausted
//	auth     fails with unauthorized
//	model    replies with the thread's model and effort
//	system   replies with the developer instructions and skill roots
//	crash    exits at once
//	anything else replies "Echo: TEXT" after reasoning and a command
//
// CODEX_FAKE_LOG, when set, receives one line per request: its method and
// parameters. CODEX_FAKE_VERSION replaces the version it reports.
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/regb/workitem/internal/agentdriver/codex/websocket"
)

func version() string {
	if v := os.Getenv("CODEX_FAKE_VERSION"); v != "" {
		return v
	}
	return "0.177.1"
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && (args[0] == "--version" || args[0] == "-V") {
		fmt.Println("codex-cli " + version())
		return
	}
	if len(args) > 0 && args[0] == "exec" {
		prompt, _ := io.ReadAll(os.Stdin)
		logCall("exec", map[string]any{"args": args[1:], "home": os.Getenv("CODEX_HOME")})
		fmt.Println("Invoked: " + strings.TrimSpace(string(prompt)))
		return
	}
	if len(args) > 0 && args[0] == "resume" {
		os.Exit(tui(args[1:]))
	}
	if len(args) == 0 || args[0] != "app-server" {
		fmt.Fprintln(os.Stderr, "fake codex: unsupported command", args)
		os.Exit(2)
	}
	s := &server{clients: map[*client]bool{}, threads: map[string]*thread{}, waiting: map[string]chan json.RawMessage{}}
	for i, arg := range args {
		if arg == "--listen" && i+1 < len(args) {
			logCall("listen", map[string]any{"args": args[1:]})
			s.listen(strings.TrimPrefix(args[i+1], "unix://"))
			return
		}
	}
	s.serve(&client{out: bufio.NewWriter(os.Stdout)}, os.Stdin)
}

// listen serves WebSocket clients on a unix socket until terminated.
func (s *server) listen(path string) {
	_ = os.Remove(path)
	listener, err := net.Listen("unix", path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake codex:", err)
		os.Exit(1)
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			ws, err := websocket.Accept(conn)
			if err != nil {
				conn.Close()
				return
			}
			defer ws.Close()
			s.serve(&client{out: ws}, ws)
		}()
	}
}

func logCall(method string, params any) {
	path := os.Getenv("CODEX_FAKE_LOG")
	if path == "" {
		return
	}
	data, _ := json.Marshal(params)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", method, data)
}

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

type server struct {
	mu      sync.Mutex
	clients map[*client]bool
	threads map[string]*thread
	skills  []string
	next    int
	// waiting are requests the server sent, by ID, until answered.
	waiting map[string]chan json.RawMessage
}

type thread struct {
	id, path, cwd, model, effort, instructions string
	turn                                       *activeTurn
}

type activeTurn struct {
	id      string
	steer   chan string
	stopped chan struct{}
	once    sync.Once
}

// client is one connection: standard input and output, or a WebSocket
// on the socket the server listens on.
type client struct {
	mu  sync.Mutex
	out io.Writer
}

func (c *client) write(m any) {
	data, _ := json.Marshal(m)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.out.Write(append(data, '\n'))
	if f, ok := c.out.(interface{ Flush() error }); ok {
		f.Flush()
	}
}

func (c *client) respond(id json.RawMessage, result any) {
	c.write(map[string]any{"id": id, "result": result})
}

func (c *client) fail(id json.RawMessage, code int, text string) {
	c.write(map[string]any{"id": id, "error": map[string]any{"code": code, "message": text}})
}

// write sends to every client, as Codex sends a thread's notifications
// and requests to every client subscribed to it.
func (s *server) write(m any) {
	s.mu.Lock()
	clients := make([]*client, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
	}
	s.mu.Unlock()
	for _, c := range clients {
		c.write(m)
	}
}

func (s *server) notify(method string, params any) {
	s.write(map[string]any{"method": method, "params": params})
}

// request asks the client; its answer arrives on the channel.
func (s *server) request(method string, params any) (string, chan json.RawMessage) {
	s.mu.Lock()
	s.next++
	id := fmt.Sprintf("%d", s.next)
	ch := make(chan json.RawMessage, 1)
	s.waiting[id] = ch
	s.mu.Unlock()
	s.write(map[string]any{"id": json.RawMessage(id), "method": method, "params": params})
	return id, ch
}

func (s *server) serve(c *client, in io.Reader) {
	s.mu.Lock()
	s.clients[c] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.clients, c)
		s.mu.Unlock()
	}()
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		var m message
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		if m.Method == "" {
			s.mu.Lock()
			ch := s.waiting[string(m.ID)]
			delete(s.waiting, string(m.ID))
			s.mu.Unlock()
			if ch != nil {
				if len(m.Error) > 0 {
					ch <- nil
				} else {
					ch <- m.Result
				}
			}
			continue
		}
		logCall(m.Method, json.RawMessage(m.Params))
		if len(m.ID) == 0 {
			continue
		}
		s.handle(c, m)
	}
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func home() string { return os.Getenv("CODEX_HOME") }

func now() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// record appends rollout lines as Codex writes them.
func (t *thread) record(kind string, payload any) {
	line, _ := json.Marshal(map[string]any{"timestamp": now(), "type": kind, "payload": payload})
	f, err := os.OpenFile(t.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake codex: rollout:", err)
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

func (t *thread) event(payload map[string]any) { t.record("event_msg", payload) }

func (t *thread) summary() map[string]any {
	return map[string]any{"id": t.id, "path": t.path, "cwd": t.cwd, "status": map[string]string{"type": "idle"}, "historyMode": "paginated", "turns": []any{}}
}

func (s *server) handle(c *client, m message) {
	var p map[string]any
	_ = json.Unmarshal(m.Params, &p)
	str := func(key string) string { v, _ := p[key].(string); return v }
	switch m.Method {
	case "initialize":
		c.respond(m.ID, map[string]any{"userAgent": "wi/" + version() + " (fake)", "codexHome": home(), "platformFamily": "unix", "platformOs": "macos"})
	case "account/login/start":
		c.respond(m.ID, map[string]any{"type": str("type")})
	case "account/read":
		c.respond(m.ID, map[string]any{"account": nil, "requiresOpenaiAuth": true})
	case "skills/extraRoots/set":
		roots, _ := p["extraRoots"].([]any)
		s.mu.Lock()
		s.skills = nil
		for _, r := range roots {
			s.skills = append(s.skills, fmt.Sprint(r))
		}
		s.mu.Unlock()
		c.respond(m.ID, map[string]any{})
	case "model/list":
		efforts := func(levels ...string) []map[string]string {
			out := []map[string]string{}
			for _, l := range levels {
				out = append(out, map[string]string{"reasoningEffort": l, "description": l})
			}
			return out
		}
		c.respond(m.ID, map[string]any{"data": []any{
			map[string]any{"id": "gpt-fast", "model": "gpt-fast", "displayName": "GPT Fast", "description": "Fast", "hidden": false, "isDefault": true, "defaultReasoningEffort": "medium", "supportedReasoningEfforts": efforts("low", "medium", "high"), "inputModalities": []string{"text", "image"}},
			map[string]any{"id": "gpt-deep", "model": "gpt-deep", "displayName": "GPT Deep", "description": "Deep", "hidden": false, "isDefault": false, "defaultReasoningEffort": "high", "supportedReasoningEfforts": efforts("low", "medium", "high", "xhigh", "max", "ultra"), "inputModalities": []string{"text"}},
		}, "nextCursor": nil})
	case "thread/start":
		id := newID()
		at := time.Now()
		dir := filepath.Join(home(), "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			c.fail(m.ID, -32603, err.Error())
			return
		}
		t := &thread{id: id, path: filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+id+".jsonl"), cwd: str("cwd"), model: str("model"), instructions: str("developerInstructions")}
		if t.model == "" {
			t.model = "gpt-fast"
		}
		if config, ok := p["config"].(map[string]any); ok {
			t.effort, _ = config["model_reasoning_effort"].(string)
		}
		s.mu.Lock()
		s.threads[id] = t
		s.mu.Unlock()
		c.respond(m.ID, map[string]any{"thread": t.summary(), "model": t.model, "reasoningEffort": nullable(t.effort)})
		s.notify("thread/started", map[string]any{"thread": t.summary()})
	case "thread/inject_items":
		t := s.thread(str("threadId"))
		if t == nil {
			c.fail(m.ID, -32600, "thread not found")
			return
		}
		if _, err := os.Stat(t.path); err != nil {
			t.record("session_meta", map[string]any{"id": t.id, "session_id": t.id, "timestamp": now(), "cwd": t.cwd, "originator": "wi", "cli_version": version()})
		}
		t.record("response_item", map[string]any{"type": "message", "role": "developer", "content": []any{}})
		c.respond(m.ID, map[string]any{})
	case "thread/resume":
		id := str("threadId")
		// Another client joining a loaded thread shares it.
		if t := s.thread(id); t != nil {
			c.respond(m.ID, map[string]any{"thread": t.summary(), "model": t.model, "reasoningEffort": nullable(t.effort)})
			return
		}
		var path string
		_ = filepath.Walk(filepath.Join(home(), "sessions"), func(p string, info os.FileInfo, err error) error {
			if err == nil && strings.HasSuffix(p, "-"+id+".jsonl") {
				path = p
			}
			return nil
		})
		if path == "" {
			c.fail(m.ID, -32600, "no rollout found for thread id "+id)
			return
		}
		t := &thread{id: id, path: path, cwd: str("cwd"), model: str("model"), instructions: str("developerInstructions")}
		if t.model == "" {
			t.model = "gpt-fast"
		}
		if config, ok := p["config"].(map[string]any); ok {
			t.effort, _ = config["model_reasoning_effort"].(string)
		}
		s.mu.Lock()
		s.threads[id] = t
		s.mu.Unlock()
		c.respond(m.ID, map[string]any{"thread": t.summary(), "model": t.model, "reasoningEffort": nullable(t.effort)})
	case "turn/start":
		t := s.thread(str("threadId"))
		if t == nil {
			c.fail(m.ID, -32600, "thread not found")
			return
		}
		changed := false
		if model := str("model"); model != "" && model != t.model {
			t.model, changed = model, true
		}
		if effort := str("effort"); effort != "" && effort != t.effort {
			t.effort, changed = effort, true
		}
		turn := &activeTurn{id: newID(), steer: make(chan string, 4), stopped: make(chan struct{})}
		s.mu.Lock()
		t.turn = turn
		s.mu.Unlock()
		c.respond(m.ID, map[string]any{"turn": map[string]any{"id": turn.id, "status": "inProgress", "items": []any{}}})
		if changed {
			s.notify("thread/settings/updated", map[string]any{"threadId": t.id, "threadSettings": map[string]any{"model": t.model, "reasoningEffort": nullable(t.effort)}})
		}
		go s.run(t, turn, inputText(p["input"]), str("clientUserMessageId"))
	case "turn/steer":
		turn := s.turn(str("threadId"))
		if turn == nil || turn.id != str("expectedTurnId") {
			c.fail(m.ID, -32600, "no active turn to steer")
			return
		}
		turn.steer <- inputText(p["input"]) + "\x00" + str("clientUserMessageId")
		c.respond(m.ID, map[string]any{"turnId": turn.id})
	case "turn/interrupt":
		turn := s.turn(str("threadId"))
		if turn == nil || turn.id != str("turnId") {
			c.fail(m.ID, -32600, "no active turn")
			return
		}
		turn.once.Do(func() { close(turn.stopped) })
		c.respond(m.ID, map[string]any{})
	default:
		c.fail(m.ID, -32601, "method not found: "+m.Method)
	}
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *server) thread(id string) *thread {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threads[id]
}

// turn is the thread's active turn, which can end at any time.
func (s *server) turn(id string) *activeTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.threads[id]; t != nil {
		return t.turn
	}
	return nil
}

func inputText(v any) string {
	items, _ := v.([]any)
	parts := []string{}
	for _, item := range items {
		m, _ := item.(map[string]any)
		if text, _ := m["text"].(string); text != "" {
			parts = append(parts, text)
		}
		if m["type"] == "image" {
			parts = append(parts, "[image]")
		}
	}
	return strings.Join(parts, " ")
}

// run plays one turn.
func (s *server) run(t *thread, turn *activeTurn, text, clientID string) {
	base := map[string]any{"threadId": t.id, "turnId": turn.id}
	with := func(extra map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	t.event(map[string]any{"type": "task_started", "turn_id": turn.id})
	s.notify("turn/started", map[string]any{"threadId": t.id, "turn": map[string]any{"id": turn.id, "status": "inProgress", "items": []any{}}})
	user := func(text, clientID string) {
		id := newID()
		item := map[string]any{"type": "userMessage", "id": id, "clientId": nullable(clientID), "content": []any{map[string]any{"type": "text", "text": text}}}
		s.notify("item/started", with(map[string]any{"item": item}))
		s.notify("item/completed", with(map[string]any{"item": item}))
		t.event(map[string]any{"type": "item_completed", "thread_id": t.id, "turn_id": turn.id, "item": map[string]any{"type": "UserMessage", "id": id, "content": []any{map[string]any{"type": "text", "text": text}}}})
	}
	say := func(text string) {
		id := newID()
		s.notify("item/started", with(map[string]any{"item": map[string]any{"type": "agentMessage", "id": id, "text": ""}}))
		half := len(text) / 2
		for _, delta := range []string{text[:half], text[half:]} {
			if delta != "" {
				s.notify("item/agentMessage/delta", with(map[string]any{"itemId": id, "delta": delta}))
			}
		}
		s.notify("item/completed", with(map[string]any{"item": map[string]any{"type": "agentMessage", "id": id, "text": text}}))
		t.event(map[string]any{"type": "item_completed", "thread_id": t.id, "turn_id": turn.id, "item": map[string]any{"type": "AgentMessage", "id": id, "content": []any{map[string]any{"type": "Text", "text": text}}}})
	}
	finish := func(status string, failure map[string]any, storedFailure map[string]any, last string) {
		s.mu.Lock()
		if t.turn == turn {
			t.turn = nil
		}
		s.mu.Unlock()
		switch status {
		case "interrupted":
			t.event(map[string]any{"type": "turn_aborted", "turn_id": turn.id, "reason": "interrupted"})
		default:
			payload := map[string]any{"type": "task_complete", "turn_id": turn.id, "last_agent_message": nullable(last)}
			if storedFailure != nil {
				payload["error"] = storedFailure
			}
			t.event(payload)
		}
		s.notify("turn/completed", map[string]any{"threadId": t.id, "turn": map[string]any{"id": turn.id, "status": status, "items": []any{}, "error": failure}})
	}
	user(text, clientID)
	lower := strings.ToLower(text)
	switch {
	case lower == "crash":
		fmt.Fprintln(os.Stderr, "fake codex: crashed on purpose")
		os.Exit(3)
	case lower == "quota":
		reset := time.Now().Add(time.Hour).Unix()
		t.event(map[string]any{"type": "token_count", "info": nil, "rate_limits": map[string]any{"limit_id": "codex", "primary": map[string]any{"used_percent": 100.0, "window_minutes": 300, "resets_at": reset}, "secondary": nil}})
		s.notify("account/rateLimits/updated", map[string]any{"rateLimits": map[string]any{"limitId": "codex", "primary": map[string]any{"usedPercent": 100, "windowDurationMins": 300, "resetsAt": reset}}})
		message := "You've hit your usage limit. Try again later."
		s.notify("error", with(map[string]any{"error": map[string]any{"message": message, "codexErrorInfo": "usageLimitExceeded"}, "willRetry": false}))
		finish("failed", map[string]any{"message": message, "codexErrorInfo": "usageLimitExceeded"}, map[string]any{"message": message, "codex_error_info": "usage_limit_exceeded"}, "")
		return
	case lower == "auth":
		message := "unexpected status 401 Unauthorized: auth error code: invalid_api_key"
		s.notify("error", with(map[string]any{"error": map[string]any{"message": message, "codexErrorInfo": map[string]any{"httpConnectionFailed": map[string]any{"httpStatusCode": 401}}}, "willRetry": false}))
		finish("failed", map[string]any{"message": message, "codexErrorInfo": "unauthorized"}, map[string]any{"message": message, "codex_error_info": "unauthorized"}, "")
		return
	case lower == "model":
		reply := fmt.Sprintf("Model: %s %s", t.model, t.effort)
		say(reply)
		finish("completed", nil, nil, reply)
		return
	case lower == "system":
		s.mu.Lock()
		roots := append([]string(nil), s.skills...)
		s.mu.Unlock()
		skills := []string{}
		for _, root := range roots {
			entries, _ := os.ReadDir(root)
			for _, e := range entries {
				skills = append(skills, e.Name())
			}
		}
		sort.Strings(skills)
		reply := "System: " + t.instructions + "\nSkills: " + strings.Join(skills, ",")
		say(reply)
		finish("completed", nil, nil, reply)
		return
	case lower == "ask":
		requestID, answers := s.request("item/tool/requestUserInput", with(map[string]any{"itemId": "call-ask", "isBlocking": true, "questions": []any{
			map[string]any{"id": "color", "header": "Color", "question": "Which color?", "isOther": false, "isSecret": false, "options": []any{map[string]any{"label": "Red", "description": "warm"}, map[string]any{"label": "Green", "description": "calm"}}},
			map[string]any{"id": "name", "header": "Name", "question": "What name?", "isOther": true, "isSecret": false, "options": nil},
		}}))
		var answer json.RawMessage
		select {
		case answer = <-answers:
		case <-turn.stopped:
			// Codex resolves a pending request when its turn ends.
			s.notify("serverRequest/resolved", map[string]any{"threadId": t.id, "requestId": json.RawMessage(requestID)})
			finish("interrupted", nil, nil, "")
			return
		}
		var parsed struct {
			Answers map[string]struct {
				Answers []string `json:"answers"`
			} `json:"answers"`
		}
		_ = json.Unmarshal(answer, &parsed)
		reply := "Chose: " + strings.Join(parsed.Answers["color"].Answers, "+") + " " + strings.Join(parsed.Answers["name"].Answers, "+")
		say(reply)
		finish("completed", nil, nil, reply)
		return
	case strings.HasPrefix(lower, "hold"):
		say("Working on it.")
		select {
		case steer := <-turn.steer:
			text, clientID, _ := strings.Cut(steer, "\x00")
			user(text, clientID)
			reply := "Echo: " + text
			say(reply)
			finish("completed", nil, nil, reply)
		case <-turn.stopped:
			finish("interrupted", nil, nil, "")
		case <-time.After(30 * time.Second):
			finish("completed", nil, nil, "Working on it.")
		}
		return
	}
	reasoning := newID()
	s.notify("item/started", with(map[string]any{"item": map[string]any{"type": "reasoning", "id": reasoning, "summary": []any{}, "content": []any{}}}))
	s.notify("item/reasoning/summaryTextDelta", with(map[string]any{"itemId": reasoning, "delta": "Thinking about it.", "summaryIndex": 0}))
	s.notify("item/completed", with(map[string]any{"item": map[string]any{"type": "reasoning", "id": reasoning, "summary": []any{"Thinking about it."}, "content": []any{}}}))
	t.event(map[string]any{"type": "item_completed", "thread_id": t.id, "turn_id": turn.id, "item": map[string]any{"type": "Reasoning", "id": reasoning, "summary_text": []any{"Thinking about it."}, "raw_content": []any{}}})
	command := newID()
	started := map[string]any{"type": "commandExecution", "id": command, "command": "/bin/zsh -lc 'cat file'", "cwd": t.cwd, "status": "inProgress", "aggregatedOutput": nil, "exitCode": nil}
	s.notify("item/started", with(map[string]any{"item": started}))
	s.notify("item/commandExecution/outputDelta", with(map[string]any{"itemId": command, "delta": "file contents"}))
	done := map[string]any{"type": "commandExecution", "id": command, "command": "/bin/zsh -lc 'cat file'", "cwd": t.cwd, "status": "completed", "aggregatedOutput": "file contents", "exitCode": 0}
	s.notify("item/completed", with(map[string]any{"item": done}))
	t.event(map[string]any{"type": "item_completed", "thread_id": t.id, "turn_id": turn.id, "item": map[string]any{"type": "CommandExecution", "id": command, "command": []string{"/bin/zsh", "-lc", "cat file"}, "status": "completed", "aggregated_output": "file contents", "exit_code": 0}})
	reply := "Echo: " + text
	say(reply)
	t.event(map[string]any{"type": "token_count", "info": nil, "rate_limits": map[string]any{"limit_id": "codex", "primary": map[string]any{"used_percent": 10.0, "window_minutes": 300, "resets_at": time.Now().Add(time.Hour).Unix()}}})
	finish("completed", nil, nil, reply)
}
