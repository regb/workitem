package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agentdriver/acp"
)

// A prompt's result carries the sum of its requests, as agy 1.5.14 sends it
// after one usage update per request.
func TestPromptUsageIsJournaledAndDecoded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conversation.jsonl")
	j, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	rt := &runtime{journal: j, content: &protocol.ContentServer{}, emitFn: func(protocol.RuntimeEvent) {}}
	rt.request.Runtime.ID = "r"
	rt.options = []acp.ConfigOption{{ID: "model", Category: "model", CurrentValue: "gemini-4-neon"}}
	rt.begin("c", "")
	rt.turn.inflight = 1
	for _, used := range []int64{0, 9074, 9211} {
		rt.update(acp.SessionUpdate{Kind: acp.UpdateUsage, Used: used})
	}
	var result acp.PromptResult
	if err := json.Unmarshal([]byte(`{"stopReason":"end_turn","usage":{"inputTokens":2299,"outputTokens":11,"cachedReadTokens":6654,"cachedWriteTokens":0,"thoughtTokens":9,"totalTokens":8964}}`), &result); err != nil {
		t.Fatal(err)
	}
	rt.promptDone(promptDone{result: result})
	// A failed prompt reports none.
	rt.begin("c2", "")
	rt.turn.inflight = 1
	rt.promptDone(promptDone{err: errors.New("broken")})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := [][]byte{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		lines = append(lines, []byte(line))
	}
	response, err := conversationOperation(context.Background(), protocol.Request{Operation: protocol.OperationConversationDecode, Conversation: &protocol.ConversationRequest{StartLine: 1, Lines: lines}})
	if err != nil || len(response.Usage) != 1 {
		t.Fatalf("%+v %v\n%s", response.Usage, err, data)
	}
	u := response.Usage[0]
	if u.Requests != 2 || u.Input != 2299 || u.CacheRead != 6654 || u.Output != 11 || u.Reasoning != 9 || u.Model != "gemini-4-neon" || u.Key == "" || u.Timestamp.IsZero() {
		t.Fatalf("%+v", u)
	}
	// Usage is no message.
	page, err := historyPage(path, "", 10)
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("%+v %v", page.Messages, err)
	}
}
