package codex

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	protocol "github.com/regb/workitem/agentdriver/protocol"
)

func decodeUsage(t *testing.T, data []byte) []protocol.UsageRecord {
	t.Helper()
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	response, err := conversationOperation(context.Background(), protocol.Request{Operation: protocol.OperationConversationDecode, Conversation: &protocol.ConversationRequest{StartLine: 1, Lines: lines}})
	if err != nil {
		t.Fatal(err)
	}
	return response.Usage
}

// The fixture is a real rollout of five requests. Its token_count events
// repeat the last request's usage three more times, when only the rate
// limits changed.
func TestDecodeReportsUsageOfARealRollout(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "rollout-0.177.1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	records, counts := map[string]int64{}, map[string]int64{}
	events, model := 0, ""
	for _, u := range decodeUsage(t, data) {
		switch {
		case u.Kind == protocol.UsageModel:
			model = u.Model
		case u.Fallback:
			events++
			counts[u.Key] = u.Input + u.CacheRead + u.Output
		default:
			records[u.Key] = u.Input + u.CacheRead + u.Output
			if u.Model == "" || u.Reasoning != 3 || u.Timestamp.IsZero() {
				t.Errorf("%+v", u)
			}
		}
	}
	sum := func(m map[string]int64) (total int64) {
		for _, v := range m {
			total += v
		}
		return
	}
	// 550 is the thread's own final total_tokens.
	if len(records) != 5 || sum(records) != 550 || events != 8 || len(counts) != 5 || sum(counts) != 550 || model != "gpt-fake-2" {
		t.Fatalf("records %v, %d events %v, model %q", records, events, counts, model)
	}
}

func TestDecodeSplitsCachedInput(t *testing.T) {
	got := decodeUsage(t, []byte(`{"timestamp":"2026-12-01T10:00:00Z","type":"token_usage_record","payload":{"thread_id":"t","response_id":"r","model":"gpt-6.2-sol","usage":{"input_tokens":100,"cached_input_tokens":60,"cache_write_input_tokens":10,"output_tokens":7,"reasoning_output_tokens":3,"total_tokens":107}}}`))
	if len(got) != 1 || got[0].Input != 30 || got[0].CacheRead != 60 || got[0].CacheWrite != 10 || got[0].Output != 7 || got[0].Reasoning != 3 || got[0].Key != "r" {
		t.Fatalf("%+v", got)
	}
}

func TestChildThreadsKeepOnlyTheirOwnUsage(t *testing.T) {
	sessions, dir := t.TempDir(), t.TempDir()
	day := filepath.Join(sessions, "2026", "12", "01")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	const parent, child = "01a26708-0d7a-7c52-86ea-379041b628da", "01a26708-0d7a-7c52-86ea-379041b628db"
	record := func(thread, response string) string {
		return fmt.Sprintf(`{"timestamp":"2026-12-01T10:00:00Z","type":"token_usage_record","payload":{"thread_id":%q,"response_id":%q,"model":"m","usage":{"input_tokens":1,"output_tokens":1}}}`, thread, response) + "\n"
	}
	main := filepath.Join(day, "rollout-2026-12-01T10-00-00-"+parent+".jsonl")
	rollout := filepath.Join(day, "rollout-2026-12-01T10-00-01-"+child+".jsonl")
	write := func(path, data string) {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if _, err := file.WriteString(data); err != nil {
			t.Fatal(err)
		}
	}
	write(main, record(parent, "p1"))
	write(rollout, record(parent, "p1")+`{"type":"event_msg","payload":{"type":"x","text":"SECRET \"token_usage_record\""}}`+"\n"+record(child, "c1")+`{"partial`)
	sync := newThreads(sessions, main, dir)
	if err := sync.sync(true); err != nil {
		t.Fatal(err)
	}
	write(rollout, `":1}`+"\n"+record(child, "c2"))
	if err := sync.sync(false); err != nil {
		t.Fatal(err)
	}
	if err := sync.sync(true); err != nil {
		t.Fatal(err)
	}
	if err := sync.sync(true); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, usageSupport().Files))
	if err != nil || len(files) != 1 || filepath.Base(files[0]) != child+".jsonl" {
		t.Fatalf("%v %v", files, err)
	}
	data, _ := os.ReadFile(files[0])
	if string(data) != record(child, "c1")+record(child, "c2") {
		t.Fatalf("%s", data)
	}
}

func TestInvokeAnswerReportsUsage(t *testing.T) {
	answer, err := invokeAnswer(strings.Join([]string{
		`{"type":"thread.started","thread_id":"t"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"A title"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":13896,"cached_input_tokens":11392,"output_tokens":5}}`,
	}, "\n"), "gpt-6.2-sol")
	if err != nil || answer.Text != "A title" || len(answer.Usage) != 1 || answer.Usage[0].Input != 2504 || answer.Usage[0].CacheRead != 11392 || answer.Usage[0].Model != "gpt-6.2-sol" {
		t.Fatalf("%+v %v", answer, err)
	}
	if plain, err := invokeAnswer("A title\n", ""); err != nil || plain.Text != "A title" || plain.Usage != nil {
		t.Fatalf("%+v %v", plain, err)
	}
	if _, err := invokeAnswer(`{"type":"turn.failed","error":{"message":"no access"}}`, ""); err == nil || !strings.Contains(err.Error(), "no access") {
		t.Fatalf("failed turn: %v", err)
	}
}
