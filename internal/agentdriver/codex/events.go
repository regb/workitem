package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agentdriver/acp"
)

// threadParams are the fields every thread notification carries.
type threadParams struct {
	ThreadID string          `json:"threadId"`
	TurnID   string          `json:"turnId"`
	Turn     *wireTurn       `json:"turn"`
	Item     json.RawMessage `json:"item"`
	ItemID   string          `json:"itemId"`
	Delta    string          `json:"delta"`
	// error
	Error     *wireError `json:"error"`
	WillRetry bool       `json:"willRetry"`
	// thread/settings/updated
	ThreadSettings *struct {
		Model           string  `json:"model"`
		ReasoningEffort *string `json:"reasoningEffort"`
		Effort          *string `json:"effort"`
	} `json:"threadSettings"`
	// account/rateLimits/updated
	RateLimits *wireRateLimits `json:"rateLimits"`
	// serverRequest/resolved
	RequestID json.RawMessage `json:"requestId"`
}

// wireItem is a thread item as the app-server sends it.
type wireItem struct {
	Type             string          `json:"type"`
	ID               string          `json:"id"`
	ClientID         *string         `json:"clientId"`
	Text             string          `json:"text"`
	Summary          []string        `json:"summary"`
	Content          json.RawMessage `json:"content"`
	Command          string          `json:"command"`
	AggregatedOutput *string         `json:"aggregatedOutput"`
	ExitCode         *int            `json:"exitCode"`
	Status           string          `json:"status"`
	Changes          json.RawMessage `json:"changes"`
	Server           string          `json:"server"`
	Tool             string          `json:"tool"`
	Arguments        json.RawMessage `json:"arguments"`
	Result           json.RawMessage `json:"result"`
	Error            json.RawMessage `json:"error"`
	Query            string          `json:"query"`
	Path             string          `json:"path"`
	// raw is the whole item, for a kind the driver does not know.
	raw json.RawMessage
}

// incoming handles a notification or request from the app-server.
func (rt *runtime) incoming(ctx context.Context, in acp.Incoming) {
	if in.IsRequest() {
		rt.serverRequest(in)
		return
	}
	var p threadParams
	if json.Unmarshal(in.Params, &p) != nil {
		return
	}
	switch in.Method {
	case "account/rateLimits/updated":
		if p.RateLimits != nil {
			rt.limits.merge(p.RateLimits.snapshot())
		}
		return
	case "serverRequest/resolved":
		// Another client, such as the TUI, answered the question.
		if q := rt.question; q != nil && string(p.RequestID) == string(q.id) {
			rt.answered = q.itemID
			rt.dropQuestion()
		}
		return
	}
	// The app-server serves other threads too, as the TUI's helpers.
	if p.ThreadID != rt.thread {
		return
	}
	switch in.Method {
	case "thread/settings/updated":
		if s := p.ThreadSettings; s != nil {
			if s.Model != "" {
				rt.model = s.Model
			}
			if s.ReasoningEffort != nil {
				rt.effort = *s.ReasoningEffort
			} else if s.Effort != nil {
				rt.effort = *s.Effort
			}
			rt.reportSettings()
		}
	case "model/rerouted":
		var rerouted struct {
			ToModel string `json:"toModel"`
		}
		if json.Unmarshal(in.Params, &rerouted) == nil && rerouted.ToModel != "" {
			rt.model = rerouted.ToModel
			rt.reportSettings()
		}
	case "turn/started":
		if p.Turn == nil {
			return
		}
		if rt.turn == nil {
			// A turn Codex or another client started.
			rt.begin(p.Turn.ID, "", "")
		} else if rt.turn.id == "" {
			rt.turn.id = p.Turn.ID
			rt.sendSteers(ctx)
		}
	case "turn/completed":
		if p.Turn == nil || rt.turn == nil || rt.turn.id != "" && rt.turn.id != p.Turn.ID {
			return
		}
		rt.turn.id = p.Turn.ID
		rt.settle(ctx, p.Turn.Status, p.Turn.Error)
	case "error":
		if p.Error == nil || rt.turn == nil {
			return
		}
		if p.WillRetry {
			rt.content.SetActivity("Reconnecting")
			return
		}
		rt.turn.failure = p.Error
	case "item/started":
		rt.itemStarted(p)
	case "item/completed":
		rt.itemCompleted(p)
	case "item/agentMessage/delta":
		if t := rt.current(p.TurnID); t != nil && p.Delta != "" {
			text := p.Delta
			// A later message of the same reply starts a paragraph.
			if t.itemText[p.ItemID] == "" && t.text() != "" && len(t.parts) > 0 && t.parts[len(t.parts)-1].IsText() && !strings.HasPrefix(text, "\n") {
				text = "\n\n" + text
			}
			t.itemText[p.ItemID] += p.Delta
			t.write(text)
			rt.content.Update(protocol.EventMessageDelta, text, "")
		}
	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		if t := rt.current(p.TurnID); t != nil && p.Delta != "" {
			t.itemText[p.ItemID] += p.Delta
			t.think(p.Delta)
			rt.content.Thought(p.Delta)
		}
	case "item/commandExecution/outputDelta":
		if t := rt.current(p.TurnID); t != nil {
			if i, ok := t.toolIndex[p.ItemID]; ok {
				tool := t.parts[i].Tool
				tool.Output = bounded(tool.Output + p.Delta)
				rt.content.UpdateTool(protocol.EventToolUpdated, "", tool.ID, tool.Name, tool.Input, tool.Output, false)
			}
		}
	case "thread/compacted":
		rt.content.SetActivity("Compacting")
	}
}

// current is the open turn, when the notification belongs to it.
func (rt *runtime) current(turnID string) *turn {
	t := rt.turn
	if t == nil || turnID != "" && t.id != "" && turnID != t.id {
		return nil
	}
	return t
}

func (rt *runtime) itemStarted(p threadParams) {
	t := rt.current(p.TurnID)
	if t == nil {
		return
	}
	var item wireItem
	if json.Unmarshal(p.Item, &item) != nil || !wireToolItem(item.Type) {
		if item.Type == "contextCompaction" {
			rt.content.SetActivity("Compacting")
		}
		return
	}
	item.raw = p.Item
	if _, known := t.toolIndex[item.ID]; known || t.tools >= 256 {
		return
	}
	t.tools++
	tool := wireTool(item)
	tool.Status = "running"
	t.parts = append(t.parts, protocol.ToolPart(tool))
	t.toolIndex[item.ID] = len(t.parts) - 1
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventToolStarted, ToolName: compactName(tool.Name)})
	rt.content.UpdateTool(protocol.EventToolStarted, "", tool.ID, tool.Name, tool.Input, tool.Output, false)
}

func (rt *runtime) itemCompleted(p threadParams) {
	t := rt.current(p.TurnID)
	if t == nil {
		return
	}
	var item wireItem
	if json.Unmarshal(p.Item, &item) != nil {
		return
	}
	item.raw = p.Item
	switch item.Type {
	case "userMessage":
		if len(t.parts) > 0 {
			rt.saveSteered()
		}
		if item.ClientID != nil {
			if requestID, ok := rt.prompts[*item.ClientID]; ok {
				delete(rt.prompts, *item.ClientID)
				rt.content.PromptSaved(requestID, []string{item.ID})
			}
		}
		rt.content.SetActivity("Working")
		return
	case "agentMessage":
		// Deltas missed, as for a message recorded whole: write it now.
		if t.itemText[item.ID] == "" && item.Text != "" {
			text := item.Text
			if t.text() != "" && len(t.parts) > 0 && t.parts[len(t.parts)-1].IsText() {
				text = "\n\n" + text
			}
			t.itemText[item.ID] = item.Text
			t.write(text)
			rt.content.Update(protocol.EventMessageDelta, text, "")
		}
		return
	case "reasoning":
		if t.itemText[item.ID] == "" && len(item.Summary) > 0 {
			text := strings.Join(item.Summary, "\n\n")
			t.itemText[item.ID] = text
			t.think(text)
			rt.content.Thought(text)
		}
		return
	}
	if !wireToolItem(item.Type) {
		return
	}
	tool := wireTool(item)
	if i, ok := t.toolIndex[item.ID]; ok {
		if tool.Output == "" {
			tool.Output = t.parts[i].Tool.Output
		}
		t.parts[i] = protocol.ToolPart(tool)
	} else if t.tools < 256 {
		t.tools++
		t.parts = append(t.parts, protocol.ToolPart(tool))
		t.toolIndex[item.ID] = len(t.parts) - 1
		rt.content.UpdateTool(protocol.EventToolStarted, "", tool.ID, tool.Name, tool.Input, "", false)
	} else {
		return
	}
	rt.emit(protocol.RuntimeEvent{Type: protocol.EventToolCompleted, ToolName: compactName(tool.Name), Failed: tool.Status == "failed"})
	rt.content.UpdateTool(protocol.EventToolCompleted, "", tool.ID, tool.Name, tool.Input, tool.Output, tool.Status == "failed")
}

// wireToolItem reports an item that is a tool call, by its type on the
// wire.
func wireToolItem(kind string) bool {
	switch kind {
	case "userMessage", "agentMessage", "reasoning", "plan", "hookPrompt", "contextCompaction", "enteredReviewMode", "exitedReviewMode", "":
		return false
	}
	return true
}

// wireTool summarizes a tool item as live content shows it, the way
// history shows the item the rollout records.
func wireTool(item wireItem) protocol.HistoryTool {
	stored := storedItem{Type: wireToStored(item.Type), ID: item.ID, AggregatedOuput: item.AggregatedOutput, ExitCode: item.ExitCode, Status: item.Status, Changes: item.Changes, Server: item.Server, Tool: item.Tool, Arguments: item.Arguments, Result: item.Result, ErrorField: item.Error, Query: item.Query, Path: item.Path, raw: item.raw}
	if item.Command != "" {
		stored.Command, _ = json.Marshal(item.Command)
	}
	tool := storedTool(stored)
	if item.Command != "" {
		tool.Input = shellCommand(item.Command)
	}
	if item.Status == "inProgress" {
		tool.Status = "running"
	}
	return tool
}

// shellCommand shows `/bin/zsh -lc 'echo hi'` as the command it runs.
func shellCommand(command string) string {
	for _, shell := range []string{"bash", "zsh", "sh"} {
		for _, flag := range []string{" -lc ", " -c "} {
			for _, prefix := range []string{"/bin/" + shell + flag, "/usr/bin/" + shell + flag, shell + flag} {
				if rest, ok := strings.CutPrefix(command, prefix); ok {
					if len(rest) >= 2 && rest[0] == '\'' && rest[len(rest)-1] == '\'' && !strings.Contains(rest[1:len(rest)-1], "'") {
						return rest[1 : len(rest)-1]
					}
					return rest
				}
			}
		}
	}
	return command
}

// wireToStored maps an item type on the wire to its rollout name.
func wireToStored(kind string) string {
	if kind == "" {
		return ""
	}
	return strings.ToUpper(kind[:1]) + kind[1:]
}

func compactName(name string) string {
	if len(name) > 128 {
		return name[:128]
	}
	return name
}

// requestUserInput is Codex's question to the operator.
type requestUserInput struct {
	ThreadID  string `json:"threadId"`
	TurnID    string `json:"turnId"`
	ItemID    string `json:"itemId"`
	Questions []struct {
		ID       string `json:"id"`
		Header   string `json:"header"`
		Question string `json:"question"`
		IsOther  bool   `json:"isOther"`
		IsSecret bool   `json:"isSecret"`
		Options  []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
	} `json:"questions"`
}

// serverRequest answers a request from the app-server. wi runs agents
// unattended inside its own placement isolation, so approvals, which the
// default policy never asks for, are granted; questions wait for the
// operator.
func (rt *runtime) serverRequest(in acp.Incoming) {
	switch in.Method {
	case "item/tool/requestUserInput":
		var q requestUserInput
		if json.Unmarshal(in.Params, &q) != nil || q.ThreadID != rt.thread || len(q.Questions) == 0 {
			_ = rt.conn.Respond(in.ID, nil, &acp.Error{Code: -32602, Message: "wi cannot answer this question"})
			return
		}
		rt.ask(in.ID, q)
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		_ = rt.conn.Respond(in.ID, map[string]string{"decision": "accept"}, nil)
	case "execCommandApproval", "applyPatchApproval":
		_ = rt.conn.Respond(in.ID, map[string]string{"decision": "approved"}, nil)
	case "item/permissions/requestApproval":
		var params struct {
			Permissions json.RawMessage `json:"permissions"`
		}
		_ = json.Unmarshal(in.Params, &params)
		_ = rt.conn.Respond(in.ID, map[string]any{"permissions": params.Permissions, "scope": "turn"}, nil)
	case "mcpServer/elicitation/request":
		_ = rt.conn.Respond(in.ID, map[string]string{"action": "decline"}, nil)
	default:
		_ = rt.conn.Respond(in.ID, nil, &acp.Error{Code: acp.CodeMethodNotFound, Message: "wi does not provide " + in.Method})
	}
}

// ask holds a question until the operator answers it, here or in the TUI.
func (rt *runtime) ask(id json.RawMessage, q requestUserInput) {
	if rt.turn == nil {
		rt.begin(q.TurnID, "", "")
	}
	if rt.question != nil {
		// Codex asks one question at a time; a new one replaces it.
		rt.dropQuestion()
	}
	questions := []any{}
	for _, question := range q.Questions {
		text := question.Question
		if text == "" {
			text = question.Header
		}
		options := []map[string]string{}
		for _, option := range question.Options {
			options = append(options, map[string]string{"label": option.Label, "description": option.Description})
		}
		questions = append(questions, map[string]any{"question": text, "header": question.Header, "multiSelect": false, "options": options})
	}
	itemID := q.ItemID
	if itemID == "" {
		itemID = "question-" + string(id)
	}
	rt.question = &question{id: id, itemID: itemID, request: q}
	input, _ := json.Marshal(map[string]any{"questions": questions})
	rt.content.SetQuestion(itemID, "request_user_input", string(input))
}

// answer answers the pending question: each answer is keyed by its
// question's text, a choice's label or the operator's own text where the
// question takes one.
func (rt *runtime) answer(c protocol.ControlCommand) error {
	q := rt.question
	if q == nil && c.ToolCallID != "" && c.ToolCallID == rt.answered {
		return nil
	}
	if q == nil {
		return fmt.Errorf("Codex is not waiting for an answer")
	}
	if c.ToolCallID != "" && c.ToolCallID != q.itemID {
		return fmt.Errorf("Codex is waiting on another question")
	}
	answers := map[string]any{}
	for _, question := range q.request.Questions {
		key := question.Question
		if key == "" {
			key = question.Header
		}
		answer, ok := c.Answers[key]
		if !ok {
			answer, ok = c.Answers[question.Header]
		}
		if !ok {
			return fmt.Errorf("answer each of Codex's %d questions", len(q.request.Questions))
		}
		chosen := ""
		for _, option := range question.Options {
			if strings.EqualFold(strings.TrimSpace(option.Label), strings.TrimSpace(answer)) {
				chosen = option.Label
			}
		}
		if chosen == "" {
			if len(question.Options) > 0 && !question.IsOther {
				labels := []string{}
				for _, option := range question.Options {
					labels = append(labels, fmt.Sprintf("%q", option.Label))
				}
				return fmt.Errorf("Codex offers only fixed choices for %q: %s", key, strings.Join(labels, ", "))
			}
			chosen = answer
		}
		answers[question.ID] = map[string][]string{"answers": {chosen}}
	}
	if err := rt.conn.Respond(q.id, map[string]any{"answers": answers}, nil); err != nil {
		return fmt.Errorf("Codex answer delivery failed: %w", err)
	}
	rt.answered = q.itemID
	rt.dropQuestion()
	return nil
}

func (rt *runtime) dropQuestion() {
	rt.question = nil
	rt.content.SetQuestion("", "", "")
}

// codexEffort maps a wi reasoning level onto the efforts the model offers:
// the level itself, or the nearest below it, or the lowest. Without the
// model's list the level passes as is.
func (rt *runtime) codexEffort(ctx context.Context, model, level string) string {
	want := codexReasoning(level)
	efforts := rt.modelEfforts(ctx, model)
	if len(efforts) == 0 || contains(efforts, want) {
		return want
	}
	rank := func(v string) int {
		for i, l := range codexLadder {
			if l == v {
				return i
			}
		}
		return -1
	}
	best, bestRank := "", -1
	for _, e := range efforts {
		if r := rank(e); r >= 0 && r <= rank(want) && r > bestRank {
			best, bestRank = e, r
		}
	}
	if best == "" {
		best = efforts[0]
	}
	return best
}

// modelEfforts lists the efforts a model offers, asking the app-server once
// per runtime.
func (rt *runtime) modelEfforts(ctx context.Context, model string) []string {
	if rt.efforts == nil {
		rt.efforts = map[string][]string{}
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cursor := ""
		for page := 0; page < 10; page++ {
			params := map[string]any{"includeHidden": true}
			if cursor != "" {
				params["cursor"] = cursor
			}
			var result modelListResult
			if rt.conn.Call(callCtx, methodModelList, params, &result) != nil {
				break
			}
			for _, m := range result.Data {
				efforts := []string{}
				for _, e := range m.SupportedReasoningEfforts {
					efforts = append(efforts, e.ReasoningEffort)
				}
				rt.efforts[m.Model] = efforts
				rt.efforts[m.ID] = efforts
				if m.IsDefault && rt.efforts[""] == nil {
					rt.efforts[""] = efforts
				}
			}
			if result.NextCursor == nil || *result.NextCursor == "" {
				break
			}
			cursor = *result.NextCursor
		}
	}
	return rt.efforts[model]
}

// codexLadder is Codex's effort scale, shallowest first.
var codexLadder = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}

// codexReasoning is a wi reasoning level as a Codex effort.
func codexReasoning(level string) string {
	if level == "off" {
		return "none"
	}
	return level
}

// wiReasoning is a Codex effort as a wi reasoning level; Codex's deepest
// effort beyond wi's ladder reads as its top.
func wiReasoning(effort string) string {
	switch effort {
	case "":
		return ""
	case "none":
		return "off"
	case "ultra":
		return "max"
	}
	if contains(protocol.ReasoningLevels, effort) {
		return effort
	}
	return ""
}
