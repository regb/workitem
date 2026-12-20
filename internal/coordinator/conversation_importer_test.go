package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
)

const testSessionID = "01KZYHHK91GWS6FZFQZQTT1KJ2"

// conversationFixture imports an item whose primary conversation, of driver,
// holds contents. It returns the conversation's file path and its source.
func conversationFixture(t *testing.T, driver string, contents []byte) (*Database, string, string, string) {
	t.Helper()
	relative := filepath.Join("sessions", driver, testSessionID+".jsonl")
	manifest := testManifest(importTestID, driver+"-index", "Conversation index", time.Now().UTC())
	manifest.PrimaryConversation = &model.Conversation{Driver: driver, ID: testSessionID, Locator: relative}
	db, root := itemDatabase(t, manifest)
	path := filepath.Join(root, "items", importTestID, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	return db, root, path, filepath.Join("items", importTestID, relative)
}

func TestConversationImporterIndexesIncrementallyWithoutConversationContent(t *testing.T) {
	itemID := importTestID
	at := time.Now().UTC().Truncate(time.Microsecond)
	values := []map[string]any{
		{"type": "message", "timestamp": at.Format(time.RFC3339Nano), "message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": "PRIVATE_USER_PROMPT"}}}},
		{"type": "message", "timestamp": at.Add(time.Second).Format(time.RFC3339Nano), "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "toolCall", "name": "bash", "arguments": map[string]any{"secret": "PRIVATE_TOOL_ARGUMENT"}}}}},
		{"type": "toolResult", "timestamp": at.Add(2 * time.Second).Format(time.RFC3339Nano), "message": map[string]any{"role": "toolResult", "content": []map[string]any{{"type": "text", "text": "PRIVATE_TOOL_RESULT"}}}},
		{"type": "message", "timestamp": at.Add(3 * time.Second).Format(time.RFC3339Nano), "message": map[string]any{"role": "assistant", "stopReason": "stop", "content": []map[string]any{{"type": "text", "text": "PRIVATE_ASSISTANT_RESPONSE"}}}},
	}
	var contents bytes.Buffer
	for _, value := range values {
		encoded, _ := json.Marshal(value)
		contents.Write(encoded)
		contents.WriteByte('\n')
	}
	db, root, _, _ := conversationFixture(t, "pi", contents.Bytes())
	first, err := ImportConversations(context.Background(), db, root, testConversationDecoders)
	if err != nil || first.FilesImported != 1 || first.EntriesScanned != 4 || first.MalformedLines != 0 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	var index ConversationIndex
	if ok, err := db.ReadProjection(ConversationProjection, itemID, &index); err != nil || !ok || index.InferredTurnState != "idle" || index.LastUserPrompt == nil || index.LastTerminalAssistant == nil || index.LastToolActivity == nil {
		t.Fatalf("index=%+v ok=%v err=%v", index, ok, err)
	}
	var activity AttentionActivity
	if ok, err := db.ReadProjection(AttentionActivityProjection, itemID, &activity); err != nil || !ok || activity.LastRequestedAt == nil || activity.LastCompletedAt == nil {
		t.Fatalf("activity=%+v ok=%v err=%v", activity, ok, err)
	}
	databaseBytes, err := os.ReadFile(DatabasePath(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"PRIVATE_USER_PROMPT", "PRIVATE_TOOL_ARGUMENT", "PRIVATE_TOOL_RESULT", "PRIVATE_ASSISTANT_RESPONSE"} {
		if bytes.Contains(databaseBytes, []byte(secret)) {
			t.Fatalf("database contains Pi content %q", secret)
		}
	}
	second, err := ImportConversations(context.Background(), db, root, testConversationDecoders)
	if err != nil || second.EntriesScanned != 0 || second.BytesRead != 0 {
		t.Fatalf("second=%+v err=%v", second, err)
	}
}

var testConversationDecoders = ConversationDecoders{"pi": {Decode: func(_ context.Context, conversation model.Conversation, records []ConversationRecord) (DecodedConversation, error) {
	facts := make([]ConversationEventFact, 0, len(records))
	decoded := make([]bool, len(records))
	for i, record := range records {
		fact, ok := testConversationLineDecoder(conversation, record.Line, record.Raw)
		decoded[i] = ok
		if ok {
			facts = append(facts, fact)
		}
	}
	return DecodedConversation{Facts: facts, Decoded: decoded}, nil
}}}

func testConversationLineDecoder(_ model.Conversation, line uint64, raw []byte) (ConversationEventFact, bool) {
	var value struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		Timestamp string `json:"timestamp"`
		Message   struct {
			Role       string `json:"role"`
			StopReason string `json:"stopReason"`
			Content    []struct {
				Type string `json:"type"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &value) != nil {
		return ConversationEventFact{}, false
	}
	fact := ConversationEventFact{Line: line, Type: value.Type, Role: value.Message.Role, NativeID: value.ID, StopReason: value.Message.StopReason}
	fact.Timestamp, _ = time.Parse(time.RFC3339Nano, value.Timestamp)
	for _, block := range value.Message.Content {
		fact.ContentTypes = append(fact.ContentTypes, block.Type)
	}
	if fact.Role == "assistant" && fact.StopReason == "stop" {
		fact.Terminal = true
	}
	return fact, true
}

// A driver may decode a record without reporting a fact for it, as Claude
// does for meta and side-chain entries. The import must still advance:
// otherwise it re-decodes the same records on every pass.
func TestConversationImporterAdvancesPastRecordsWithoutFacts(t *testing.T) {
	itemID := importTestID
	db, root, _, _ := conversationFixture(t, "claude", []byte("{\"meta\":true}\n{\"role\":\"user\"}\n{\"meta\":true}\n{\"role\":\"assistant\"}\n"))
	calls := 0
	decoders := ConversationDecoders{"claude": {Decode: func(_ context.Context, _ model.Conversation, records []ConversationRecord) (DecodedConversation, error) {
		calls++
		facts := []ConversationEventFact{}
		decoded := make([]bool, len(records))
		for i, record := range records {
			var value struct {
				Role string `json:"role"`
			}
			decoded[i] = json.Unmarshal(record.Raw, &value) == nil
			if value.Role != "" {
				facts = append(facts, ConversationEventFact{Line: record.Line, Type: "message", Role: value.Role, Terminal: value.Role == "assistant"})
			}
		}
		return DecodedConversation{Facts: facts, Decoded: decoded}, nil
	}}}
	first, err := ImportConversations(context.Background(), db, root, decoders)
	if err != nil || len(first.Warnings) != 0 || first.EntriesScanned != 4 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	var index ConversationIndex
	if ok, err := db.ReadProjection(ConversationProjection, itemID, &index); err != nil || !ok || index.LastUserPrompt == nil || index.LastTerminalAssistant == nil {
		t.Fatalf("index=%+v ok=%v err=%v", index, ok, err)
	}
	second, err := ImportConversations(context.Background(), db, root, decoders)
	if err != nil || second.BytesRead != 0 || calls != 1 {
		t.Fatalf("second=%+v calls=%d err=%v", second, calls, err)
	}
}

// racingLock lets another import commit while this one decodes, as the
// daemon's barrier and its import loop can.
type racingLock struct {
	race func()
	mu   sync.Mutex
}

func (l *racingLock) Lock() {
	if l.race != nil {
		race := l.race
		l.race = nil
		race()
	}
	l.mu.Lock()
}
func (l *racingLock) Unlock() { l.mu.Unlock() }

func TestConversationImportsDecodeOutsideTheLockWithoutApplyingTwice(t *testing.T) {
	at := time.Now().UTC()
	line := func(role string, offset time.Duration) string {
		encoded, _ := json.Marshal(map[string]any{"type": "message", "timestamp": at.Add(offset).Format(time.RFC3339Nano), "message": map[string]any{"role": role, "stopReason": "stop"}})
		return string(encoded) + "\n"
	}
	db, root, _, source := conversationFixture(t, "pi", []byte(line("user", 0)+line("assistant", time.Second)))
	lock := &racingLock{race: func() {
		if _, err := ImportConversations(context.Background(), db, root, testConversationDecoders); err != nil {
			t.Error(err)
		}
	}}
	report, err := importConversations(context.Background(), db, root, importOptions{}, testConversationDecoders, lock)
	if err != nil || len(report.Warnings) != 0 || report.FilesImported != 0 {
		t.Fatalf("racing import report=%+v err=%v", report, err)
	}
	checkpoint, found, err := db.SourceCheckpoint(source)
	if err != nil || !found || checkpoint.RecordsImported != 2 {
		t.Fatalf("records applied twice or lost: %+v found=%v err=%v", checkpoint, found, err)
	}
}

// A malformed line is skipped and counted; a line still being written is left
// for the next import.
func TestConversationImporterSkipsMalformedAndWaitsForPartialLines(t *testing.T) {
	at := time.Now().UTC()
	line := func(role string, offset time.Duration) string {
		encoded, _ := json.Marshal(map[string]any{"type": "message", "timestamp": at.Add(offset).Format(time.RFC3339Nano), "message": map[string]any{"role": role, "stopReason": "stop"}})
		return string(encoded) + "\n"
	}
	last := line("assistant", time.Second)
	db, root, path, _ := conversationFixture(t, "pi", []byte(line("user", 0)+"{truncated\n"+last[:10]))
	first, err := ImportConversations(context.Background(), db, root, testConversationDecoders)
	if err != nil || first.EntriesScanned != 1 || first.MalformedLines != 1 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(last[10:]); err != nil {
		t.Fatal(err)
	}
	file.Close()
	second, err := ImportConversations(context.Background(), db, root, testConversationDecoders)
	if err != nil || second.EntriesScanned != 1 || second.MalformedLines != 0 {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	var index ConversationIndex
	if ok, err := db.ReadProjection(ConversationProjection, importTestID, &index); err != nil || !ok || index.EntriesScanned != 2 || index.MalformedLines != 1 || index.LastTerminalAssistant == nil {
		t.Fatalf("index=%+v ok=%v err=%v", index, ok, err)
	}
}
