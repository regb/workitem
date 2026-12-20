package codex

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/nofollow"
)

// A Codex conversation is a directory of the conversation store:
//
//	conversation.jsonl  the locator: the thread's rollout, line for line
//	codex.json          the sidecar: the thread's ID and the rollout's name
//
// Codex finds a thread only by its rollout's canonical name, under its
// home's sessions directory, and names the thread itself: the locator
// cannot be the rollout Codex writes. Each runtime restores the rollout
// from the locator into its overlay home under its canonical name, and the
// driver copies each line Codex appends back to the locator (see mirror.go),
// so the daemon's conversation index and history read Codex's own records.
const (
	locatorName = "conversation.jsonl"
	sidecarName = "codex.json"
)

// sidecar binds the conversation to its Codex thread.
type sidecar struct {
	ThreadID string `json:"thread_id"`
	// Rollout is the rollout's path in a Codex home, as
	// sessions/YYYY/MM/DD/rollout-…-THREAD.jsonl.
	Rollout string `json:"rollout"`
}

var (
	rolloutPath = regexp.MustCompile(`^sessions/\d{4}/\d{2}/\d{2}/rollout-[0-9A-Za-z_.:-]+\.jsonl$`)
	threadID    = regexp.MustCompile(`^[0-9A-Za-z-]{8,64}$`)
)

func (s sidecar) valid() bool {
	return threadID.MatchString(s.ThreadID) && rolloutPath.MatchString(s.Rollout) && strings.HasSuffix(s.Rollout, "-"+s.ThreadID+".jsonl")
}

// readSidecar reads the conversation's thread binding; the conversation
// directory is writable from an enclosing slot, so links are refused.
func readSidecar(dir string) (sidecar, bool, error) {
	var s sidecar
	file, err := nofollow.Open(dir, filepath.Join(dir, sidecarName))
	if errors.Is(err, os.ErrNotExist) {
		return s, false, nil
	}
	if err != nil {
		return s, false, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 64<<10))
	if err != nil {
		return s, false, err
	}
	if json.Unmarshal(data, &s) != nil || !s.valid() {
		return s, false, fmt.Errorf("Codex conversation sidecar is malformed")
	}
	return s, true, nil
}

// writeSidecar replaces the sidecar atomically.
func writeSidecar(dir string, s sidecar) error {
	if !s.valid() {
		return fmt.Errorf("invalid Codex thread binding")
	}
	data, _ := json.Marshal(s)
	return replaceFile(dir, sidecarName, append(data, '\n'))
}

// replaceFile writes a file of dir atomically, under a temporary name first.
func replaceFile(dir, name string, data []byte) error {
	file, err := os.CreateTemp(dir, ".wi-codex-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, name))
}

// forkConversation copies a conversation for another checkout: the
// locator and the sidecar. The new runtime resumes the copy under the same
// thread ID, which never collides, as every runtime has a Codex home of its
// own, and passes the fork's working directory when it resumes.
func forkConversation(source, target string) error {
	if !filepath.IsAbs(source) || !filepath.IsAbs(target) {
		return fmt.Errorf("Codex fork requires absolute paths")
	}
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("Codex fork target already exists")
	}
	s, ok, err := readSidecar(filepath.Dir(source))
	if err != nil {
		return err
	}
	if !ok {
		// A conversation whose agent never started has nothing to copy: the
		// fork starts as empty as its source.
		if err := unstarted(source); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		out, err := nofollow.OpenFile(filepath.Dir(target), target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		return out.Close()
	}
	targetDir := filepath.Dir(target)
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		return err
	}
	in, err := nofollow.Open(filepath.Dir(source), source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := nofollow.OpenFile(targetDir, target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return writeSidecar(targetDir, s)
}

// rolloutLine is one line of a rollout.
type rolloutLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

func (l rolloutLine) time() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
	return t
}

// eventPayload is an event_msg line's payload, of the kinds the driver
// reads.
type eventPayload struct {
	Type   string          `json:"type"`
	TurnID string          `json:"turn_id"`
	Item   json.RawMessage `json:"item"`
	// task_complete
	LastAgentMessage *string      `json:"last_agent_message"`
	Error            *storedError `json:"error"`
	// turn_aborted
	Reason string `json:"reason"`
	// error
	Message        string          `json:"message"`
	CodexErrorInfo json.RawMessage `json:"codex_error_info"`
	// token_count
	RateLimits *storedRateLimits `json:"rate_limits"`
}

type storedError struct {
	Message        string          `json:"message"`
	CodexErrorInfo json.RawMessage `json:"codex_error_info"`
}

// storedItem is a completed item as the rollout records it.
type storedItem struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Content []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL string `json:"image_url"`
		URL      string `json:"url"`
		Path     string `json:"path"`
	} `json:"content"`
	SummaryText     []string        `json:"summary_text"`
	RawContent      []string        `json:"raw_content"`
	Command         json.RawMessage `json:"command"`
	AggregatedOuput *string         `json:"aggregated_output"`
	ExitCode        *int            `json:"exit_code"`
	Status          string          `json:"status"`
	Changes         json.RawMessage `json:"changes"`
	Server          string          `json:"server"`
	Tool            string          `json:"tool"`
	Arguments       json.RawMessage `json:"arguments"`
	Result          json.RawMessage `json:"result"`
	ErrorField      json.RawMessage `json:"error"`
	Query           string          `json:"query"`
	Path            string          `json:"path"`
	// raw is the whole item, shown for a kind of tool item the driver
	// does not know.
	raw json.RawMessage
}

// maxLineBytes bounds one rollout line, which can carry tool output and
// images.
const maxLineBytes = 64 << 20

// readRollout visits each complete line with its 1-based number. A last
// line without a newline is a write in progress and is skipped; a malformed
// complete line is reported to bad, when given, and skipped.
func readRollout(path string, visit func(number uint64, line rolloutLine) error, bad func(uint64)) error {
	file, err := nofollow.Open(filepath.Dir(path), path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 64<<10)
	number := uint64(0)
	for {
		data, err := readLine(reader)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		number++
		var line rolloutLine
		if json.Unmarshal(data, &line) != nil || line.Type == "" {
			if bad != nil {
				bad(number)
			}
			continue
		}
		if err := visit(number, line); err != nil {
			return err
		}
	}
}

func readLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > maxLineBytes {
			return nil, fmt.Errorf("Codex rollout line exceeds %d bytes", maxLineBytes)
		}
		if err == nil {
			return line[:len(line)-1], nil
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return nil, err
	}
}

// sessionMeta is the rollout's first line.
type sessionMeta struct {
	ID         string `json:"id"`
	CWD        string `json:"cwd"`
	CLIVersion string `json:"cli_version"`
}

// rolloutCWD is the working directory the thread last ran in.
func rolloutCWD(path string) (string, error) {
	cwd := ""
	err := readRollout(path, func(_ uint64, line rolloutLine) error {
		var payload struct {
			CWD string `json:"cwd"`
		}
		if (line.Type == "session_meta" || line.Type == "turn_context") && json.Unmarshal(line.Payload, &payload) == nil && payload.CWD != "" {
			cwd = payload.CWD
		}
		return nil
	}, nil)
	return cwd, err
}

// event decodes an event_msg payload.
func (l rolloutLine) event() (eventPayload, bool) {
	var e eventPayload
	if l.Type != "event_msg" || json.Unmarshal(l.Payload, &e) != nil || e.Type == "" {
		return e, false
	}
	return e, true
}

// fact turns a rollout line into the coordinator's compact conversation
// fact: the operator's messages, and the end of each turn.
func fact(number uint64, line rolloutLine) (protocol.ConversationFact, bool) {
	e, ok := line.event()
	if !ok {
		return protocol.ConversationFact{}, false
	}
	f := protocol.ConversationFact{Line: number, Type: "message", Timestamp: line.time()}
	switch e.Type {
	case "item_completed":
		var item storedItem
		if json.Unmarshal(e.Item, &item) != nil {
			return f, false
		}
		switch item.Type {
		case "UserMessage":
			f.NativeID, f.Role, f.ContentTypes = item.ID, "user", []string{"text"}
			return f, true
		case "AgentMessage":
			f.Role, f.ContentTypes = "assistant", []string{"text"}
			return f, true
		}
		if toolItem(item.Type) {
			f.Role, f.ContentTypes = "assistant", []string{"tool_use"}
			return f, true
		}
	case "task_complete":
		f.Role, f.Terminal, f.StopReason = "assistant", true, "end_turn"
		if e.LastAgentMessage != nil && *e.LastAgentMessage != "" {
			f.ContentTypes = []string{"text"}
		}
		if e.Error != nil {
			f.Failed = true
			f.StopReason = "error"
			if reason := classify(e.Error.CodexErrorInfo, e.Error.Message); reason != "" {
				f.StopReason = reason
				f.UsageProvider = reasonUsageProvider(reason)
			}
		}
		return f, true
	case "turn_aborted":
		f.Role, f.Terminal, f.StopReason = "assistant", true, "aborted"
		return f, true
	}
	return f, false
}

// observe summarizes the rollout for the coordinator.
func observe(path string, now time.Time) (protocol.ConversationObservation, []string) {
	out := protocol.ConversationObservation{Source: rolloutFormat}
	info, err := nofollow.Stat(filepath.Dir(path), path)
	if err != nil {
		out.UnavailableReason = "conversation has no rollout yet"
		return out, nil
	}
	out.Exists, out.SizeBytes, out.ModTime = true, info.Size(), info.ModTime()
	err = readRollout(path, func(number uint64, line rolloutLine) error {
		out.EntriesScanned++
		f, ok := fact(number, line)
		if !ok {
			return nil
		}
		copy := f
		out.LastEvent, out.LastTurnActivity = &copy, &copy
		switch {
		case f.Role == "user":
			out.LastUserPrompt = &copy
		case f.Terminal:
			out.LastAssistantMessage, out.LastTerminalAssistant = &copy, &copy
		case len(f.ContentTypes) == 1 && f.ContentTypes[0] == "tool_use":
			out.LastToolActivity = &copy
		default:
			out.LastAssistantMessage = &copy
		}
		return nil
	}, func(uint64) { out.MalformedLines++ })
	if err != nil {
		return out, []string{"read Codex rollout: " + err.Error()}
	}
	switch {
	case out.LastTurnActivity == nil:
		out.InferredTurnState = "idle"
	case !out.LastTurnActivity.Terminal:
		out.InferredTurnState = "incomplete"
	case out.LastTurnActivity.Failed:
		out.InferredTurnState = "failed"
	default:
		out.InferredTurnState = "idle"
	}
	if out.LastTurnActivity != nil && !now.IsZero() {
		out.LastActivityAgeSeconds = int64(now.Sub(out.LastTurnActivity.Timestamp).Seconds())
	}
	return out, nil
}

// toolItem reports a completed item that is a tool call, by its type as the
// rollout records it.
func toolItem(kind string) bool {
	switch kind {
	case "UserMessage", "AgentMessage", "Reasoning", "Plan", "HookPrompt", "ContextCompaction", "EnteredReviewMode", "ExitedReviewMode", "":
		return false
	}
	return true
}

// assistantID names the reply a turn wrote before its segment-th steering
// message, as live content and history both name it.
func assistantID(turn string, segment int) string {
	return fmt.Sprintf("a-%s-%d", turn, segment)
}

// historyBuilder folds rollout lines into history messages, the same way
// the runtime builds live content: one user message per prompt, and one
// reply per turn, split where the operator steered it.
type historyBuilder struct {
	messages []protocol.HistoryMessage
	turn     string
	segment  int
	parts    []protocol.Part
	started  time.Time
	limits   rateLimitSnapshot
	pending  *storedError
}

func (b *historyBuilder) add(line rolloutLine) {
	e, ok := line.event()
	if !ok {
		return
	}
	at := line.time()
	switch e.Type {
	case "task_started":
		b.flush(at, nil)
		b.turn, b.segment, b.parts, b.pending = e.TurnID, 0, nil, nil
	case "token_count":
		if e.RateLimits != nil {
			b.limits.merge(e.RateLimits.snapshot())
		}
	case "error":
		b.pending = &storedError{Message: e.Message, CodexErrorInfo: e.CodexErrorInfo}
	case "item_completed":
		var item storedItem
		if json.Unmarshal(e.Item, &item) != nil {
			return
		}
		item.raw = e.Item
		if e.TurnID != "" && e.TurnID != b.turn {
			b.flush(at, nil)
			b.turn, b.segment, b.parts = e.TurnID, 0, nil
		}
		if item.Type == "UserMessage" {
			if len(b.parts) > 0 {
				b.flush(at, nil)
				b.segment++
			}
			b.messages = append(b.messages, userMessage(item, at))
			return
		}
		b.parts = appendItem(b.parts, item)
	case "task_complete":
		failure := e.Error
		if failure == nil && b.pending != nil && e.LastAgentMessage == nil {
			failure = b.pending
		}
		b.flush(at, failure)
		b.turn, b.parts, b.pending = "", nil, nil
	case "turn_aborted":
		m := b.flush(at, nil)
		if m != nil {
			m.Aborted = true
		} else {
			b.messages = append(b.messages, protocol.HistoryMessage{ID: assistantID(e.TurnID, b.segment), NativeIDs: []string{assistantID(e.TurnID, b.segment)}, Role: "assistant", Parts: []protocol.Part{}, Timestamp: at.Format(time.RFC3339Nano), Aborted: true})
		}
		b.turn, b.parts, b.pending = "", nil, nil
	}
}

// flush ends the reply written so far. An empty one is written only to
// report a failure.
func (b *historyBuilder) flush(at time.Time, failure *storedError) *protocol.HistoryMessage {
	if len(b.parts) == 0 && failure == nil {
		return nil
	}
	id := assistantID(b.turn, b.segment)
	m := protocol.HistoryMessage{ID: id, NativeIDs: []string{id}, Role: "assistant", Parts: b.parts, Timestamp: at.Format(time.RFC3339Nano)}
	if failure != nil && protocol.PartsText(m.Parts) == "" {
		text := strings.TrimSpace(failure.Message)
		if text == "" {
			text = "Codex failed."
		}
		m.Parts, m.Error = append(m.Parts, protocol.TextPart(text)), true
		if reason := classify(failure.CodexErrorInfo, failure.Message); reason != "" {
			m.UsageProvider = reasonUsageProvider(reason)
			if reason == reasonUsageLimit {
				if reset := usageReset(b.limits, failure.Message, at); !reset.IsZero() {
					m.UsageResetsAt = reset.UTC().Format(time.RFC3339)
				}
			}
		}
	}
	if m.Parts == nil {
		m.Parts = []protocol.Part{}
	}
	b.messages = append(b.messages, m)
	b.parts = nil
	return &b.messages[len(b.messages)-1]
}

func userMessage(item storedItem, at time.Time) protocol.HistoryMessage {
	m := protocol.HistoryMessage{ID: item.ID, NativeIDs: []string{item.ID}, Role: "user", Parts: []protocol.Part{}, Timestamp: at.Format(time.RFC3339Nano)}
	text := ""
	for _, c := range item.Content {
		switch c.Type {
		case "text", "Text":
			if text != "" {
				text += "\n"
			}
			text += c.Text
		case "image", "Image":
			if data, mime, ok := dataURL(firstNonEmpty(c.ImageURL, c.URL)); ok {
				m.Parts = append(m.Parts, protocol.ImagePart(protocol.HistoryImage{MIMEType: mime, Data: data}))
			}
		}
	}
	if text != "" {
		m.Parts = append([]protocol.Part{protocol.TextPart(text)}, m.Parts...)
	}
	return m
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// dataURL splits a base64 data URL.
func dataURL(url string) (string, string, bool) {
	rest, ok := strings.CutPrefix(url, "data:")
	if !ok {
		return "", "", false
	}
	mime, data, ok := strings.Cut(rest, ";base64,")
	if !ok || mime == "" {
		return "", "", false
	}
	return data, mime, true
}

// appendItem adds a completed item to a reply's parts.
func appendItem(parts []protocol.Part, item storedItem) []protocol.Part {
	switch item.Type {
	case "AgentMessage":
		text := ""
		for _, c := range item.Content {
			text += c.Text
		}
		if text == "" {
			return parts
		}
		if n := len(parts); n > 0 && parts[n-1].IsText() {
			text = "\n\n" + text
		}
		return protocol.AppendText(parts, text)
	case "Reasoning":
		text := strings.Join(item.SummaryText, "\n\n")
		if text == "" {
			text = strings.Join(item.RawContent, "\n\n")
		}
		if text == "" {
			return parts
		}
		return append(parts, protocol.ThoughtPart(protocol.Thought{Text: text}))
	}
	if !toolItem(item.Type) {
		return parts
	}
	return append(parts, protocol.ToolPart(storedTool(item)))
}

// storedTool summarizes a completed tool item as history shows it.
func storedTool(item storedItem) protocol.HistoryTool {
	tool := protocol.HistoryTool{ID: item.ID, Name: item.Type, Status: "completed"}
	switch item.Type {
	case "CommandExecution":
		tool.Name = "exec_command"
		var argv []string
		if json.Unmarshal(item.Command, &argv) == nil && len(argv) > 0 {
			tool.Input = commandText(argv)
		} else {
			var text string
			_ = json.Unmarshal(item.Command, &text)
			tool.Input = text
		}
		if item.AggregatedOuput != nil {
			tool.Output = bounded(*item.AggregatedOuput)
		}
		if item.ExitCode != nil && *item.ExitCode != 0 {
			tool.Status = "failed"
		}
	case "FileChange":
		tool.Name = "apply_patch"
		tool.Input = bounded(changesText(item.Changes))
	case "McpToolCall":
		tool.Name = item.Server + "." + item.Tool
		tool.Input = bounded(rawText(item.Arguments))
		tool.Output = bounded(rawText(item.Result))
		if len(item.ErrorField) > 0 && string(item.ErrorField) != "null" {
			tool.Status, tool.Output = "failed", bounded(rawText(item.ErrorField))
		}
	case "DynamicToolCall":
		tool.Name = item.Tool
		tool.Input = bounded(rawText(item.Arguments))
	case "WebSearch":
		tool.Name, tool.Input = "web_search", item.Query
	case "ImageView":
		tool.Name, tool.Input = "view_image", item.Path
	default:
		// A kind newer than the driver (Codex adds them): show what it
		// holds rather than an empty call.
		tool.Input = bounded(otherFields(item.raw))
	}
	switch item.Status {
	case "failed", "declined":
		tool.Status = "failed"
	}
	return tool
}

// otherFields shows an item's fields but its type, ID and status, as
// indented JSON, or nothing when it has no other.
func otherFields(raw json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	for _, name := range []string{"type", "id", "status"} {
		delete(fields, name)
	}
	if len(fields) == 0 {
		return ""
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return ""
	}
	return string(out)
}

// commandText shows a command as the shell line it runs.
func commandText(argv []string) string {
	if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") {
		return argv[2]
	}
	return strings.Join(argv, " ")
}

// changesText lists a patch's files and diffs.
func changesText(raw json.RawMessage) string {
	var changes []struct {
		Path string `json:"path"`
		Diff string `json:"diff"`
		Kind any    `json:"kind"`
	}
	if json.Unmarshal(raw, &changes) == nil {
		parts := []string{}
		for _, c := range changes {
			parts = append(parts, "--- "+c.Path+"\n"+c.Diff)
		}
		return strings.Join(parts, "\n")
	}
	var byPath map[string]json.RawMessage
	if json.Unmarshal(raw, &byPath) == nil {
		parts := []string{}
		for path := range byPath {
			parts = append(parts, path)
		}
		return strings.Join(parts, "\n")
	}
	return rawText(raw)
}

func rawText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}

// bounded keeps a tool field within live content's limits.
func bounded(value string) string {
	const limit = 16 << 10
	if len(value) <= limit {
		return value
	}
	end := limit
	for end > 0 && value[end]&0xc0 == 0x80 {
		end--
	}
	return value[:end] + "\n[truncated]"
}

// readHistory folds the whole rollout into messages.
func readHistory(path string) ([]protocol.HistoryMessage, error) {
	b := &historyBuilder{}
	err := readRollout(path, func(_ uint64, line rolloutLine) error {
		b.add(line)
		return nil
	}, nil)
	if err != nil {
		return nil, err
	}
	// A turn still running shows what it wrote so far.
	if len(b.parts) > 0 {
		b.flush(time.Now(), nil)
	}
	return b.messages, nil
}

// historyPage is the latest page of up to limit messages before beforeID.
func historyPage(path, beforeID string, limit int) (protocol.History, error) {
	messages, err := readHistory(path)
	if err != nil {
		return protocol.History{}, err
	}
	end := len(messages)
	if beforeID != "" {
		end = -1
		for i, m := range messages {
			if m.ID == beforeID {
				end = i
			}
		}
		if end < 0 {
			return protocol.History{}, fmt.Errorf("unknown history entry %q", beforeID)
		}
	}
	start := end - limit
	if start < 0 {
		start = 0
	}
	page := protocol.History{Messages: messages[start:end]}
	if page.Messages == nil {
		page.Messages = []protocol.HistoryMessage{}
	}
	if start > 0 {
		page.HasMore, page.BeforeID = true, messages[start].ID
	}
	if n := len(messages); n > 0 {
		page.LeafID = messages[n-1].ID
	}
	for _, m := range page.Messages {
		page.NativeEntryIDs = append(page.NativeEntryIDs, m.ID)
	}
	return page, nil
}

// unstarted checks that a conversation without a thread binding has nothing
// in it yet: wi creates the locator empty, and the first runtime binds it.
func unstarted(locator string) error {
	info, err := os.Lstat(locator)
	if errors.Is(err, os.ErrNotExist) || err == nil && info.Mode().IsRegular() && info.Size() == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("Codex conversation has a rollout but no thread binding")
}
