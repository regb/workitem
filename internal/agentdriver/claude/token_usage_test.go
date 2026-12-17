package claude

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	protocol "github.com/regb/workitem/agentdriver/protocol"
)

// transcriptUsage is a transcript as Claude writes it: a request's reply as
// one line per content block, the first with a partial output count.
func transcriptUsage() []string {
	assistant := func(second int, id, request, model, usage string) string {
		return fmt.Sprintf(`{"type":"assistant","uuid":"a%d","sessionId":"s","cwd":"/w","timestamp":"2026-12-01T10:00:%02dZ","requestId":%q,"message":{"id":%q,"role":"assistant","model":%q,"content":[{"type":"text","text":"SECRET"}],"usage":%s}}`, second, second, request, id, model, usage)
	}
	full := `{"input_tokens":3,"cache_creation_input_tokens":100,"cache_read_input_tokens":2000,"output_tokens":%d,"output_tokens_details":{"thinking_tokens":20},"cache_creation":{"ephemeral_5m_input_tokens":40,"ephemeral_1h_input_tokens":60},"server_tool_use":{"web_search_requests":1},"speed":%q}`
	return []string{
		`{"type":"user","uuid":"u1","sessionId":"s","cwd":"/w","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"SECRET"}}`,
		assistant(1, "msg_1", "req_1", "claude-opus-5-5", fmt.Sprintf(full, 2, "standard")),
		assistant(2, "msg_1", "req_1", "claude-opus-5-5", fmt.Sprintf(full, 50, "standard")),
		assistant(3, "msg_2", "req_2", "claude-opus-5-5", fmt.Sprintf(full, 7, "fast")),
		// An older version: no details.
		assistant(4, "msg_3", "req_3", "claude-opus-4-8", `{"input_tokens":5,"output_tokens":6}`),
		assistant(5, "msg_4", "", syntheticModel, `{"input_tokens":0,"output_tokens":0}`),
		`{"type":"system","subtype":"compact_boundary","uuid":"c1","timestamp":"2026-12-01T10:00:06Z","compactMetadata":{"preTokens":1}}`,
		strings.Replace(assistant(7, "msg_5", "req_5", "claude-haiku-5-5", `{"input_tokens":1,"output_tokens":1}`), `"type":"assistant"`, `"type":"assistant","parentUuid":"a1","isSidechain":true`, 1),
		// The launching message, copied to a subagent's transcript.
		strings.Replace(assistant(8, "msg_1", "req_1", "claude-opus-5-5", fmt.Sprintf(full, 50, "standard")), `"type":"assistant"`, `"type":"assistant","parentUuid":null,"isSidechain":true`, 1),
	}
}

func decodeUsage(t *testing.T, lines []string) protocol.ConversationResponse {
	t.Helper()
	raw := make([][]byte, len(lines))
	for i, line := range lines {
		raw[i] = []byte(line)
	}
	response, err := conversationOperation(protocol.Request{Operation: protocol.OperationConversationDecode, Conversation: &protocol.ConversationRequest{StartLine: 1, Lines: raw}})
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func TestDecodeReportsUsage(t *testing.T) {
	response := decodeUsage(t, append(transcriptUsage(), "malformed"))
	want := []struct {
		key, kind, model string
		output           int64
	}{
		{"msg_1:req_1", protocol.UsageRequest, "claude-opus-5-5", 2},
		{"msg_1:req_1", protocol.UsageRequest, "claude-opus-5-5", 50},
		{"msg_2:req_2", protocol.UsageRequest, "claude-opus-5-5-fast", 7},
		{"msg_3:req_3", protocol.UsageRequest, "claude-opus-4-8", 6},
		{"compact:c1", protocol.UsageCompaction, "", 0},
		{"msg_5:req_5", protocol.UsageSubagent, "claude-haiku-5-5", 1},
	}
	if len(response.Usage) != len(want) {
		t.Fatalf("%d records: %+v", len(response.Usage), response.Usage)
	}
	for i, w := range want {
		got := response.Usage[i]
		if got.Key != w.key || got.Kind != w.kind || got.Model != w.model || got.Output != w.output || got.Timestamp.IsZero() {
			t.Errorf("record %d: %+v, want %+v", i, got, w)
		}
	}
	first := response.Usage[1]
	first.Timestamp = response.Usage[0].Timestamp
	if want := (protocol.UsageRecord{Line: 3, Key: "msg_1:req_1", Kind: protocol.UsageRequest, Model: "claude-opus-5-5", Timestamp: first.Timestamp, Input: 3, CacheRead: 2000, CacheWrite: 100, CacheWriteLong: 60, Output: 50, Reasoning: 20, WebSearches: 1}); !reflect.DeepEqual(first, want) {
		t.Errorf("classes: %+v, want %+v", first, want)
	}
	if !response.Usage[4].Missing {
		t.Error("the compaction's tokens are not marked missing")
	}
	// The subagent's line has usage but is no fact of the conversation.
	if n := len(response.Facts); n != 6 {
		t.Errorf("%d facts", n)
	}
}

func TestInvokeAnswerReportsUsageByModel(t *testing.T) {
	answer, err := invokeAnswer(`{"type":"result","is_error":false,"result":"A title\n","modelUsage":{"claude-haiku-5-5":{"inputTokens":2,"outputTokens":4,"cacheReadInputTokens":5,"cacheCreationInputTokens":613,"cacheCreationEphemeral1hInputTokens":613,"webSearchRequests":0,"thinkingTokens":1,"costUSD":0.0001248}}}`)
	if err != nil || answer.Text != "A title" || len(answer.Usage) != 1 {
		t.Fatalf("%+v %v", answer, err)
	}
	u := answer.Usage[0]
	if u.Model != "claude-haiku-5-5" || u.Kind != protocol.UsageInvocation || u.Input != 2 || u.Output != 4 || u.CacheRead != 5 || u.CacheWriteLong != 613 || u.NativeCostMicroUSD != 125 {
		t.Fatalf("%+v", u)
	}
	if _, err := invokeAnswer(`{"type":"result","is_error":true,"result":"Invalid API key\nmore"}`); err == nil || !strings.Contains(err.Error(), "Invalid API key") {
		t.Fatalf("error result: %v", err)
	}
}

func TestUsageFilesNameTheSubagentTranscripts(t *testing.T) {
	locator := filepath.Join("/item/sessions/claude", uuid("x")+".jsonl")
	glob := strings.ReplaceAll(usageSupport().Files, "{name}", uuid("x"))
	if ok, err := filepath.Match(filepath.Join(filepath.Dir(locator), glob), filepath.Join(subagentDir(locator), "agent-1.jsonl")); err != nil || !ok {
		t.Fatalf("%q does not match a subagent's transcript: %v", glob, err)
	}
}
