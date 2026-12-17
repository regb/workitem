package pi

import (
	"testing"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
)

func TestUsageRecord(t *testing.T) {
	message := `{"type":"message","id":"e1","timestamp":"2026-12-01T10:00:00Z","message":{"role":"assistant","provider":"openai-codex","model":"gpt-6.1-sol","content":[],"usage":{"input":74,"output":5,"cacheRead":10,"cacheWrite":2,"reasoning":3,"totalTokens":91,"cost":{"total":0.000198,"totalFromProvider":false}}}}`
	u, ok := UsageRecord(4, []byte(message))
	if !ok || u.Line != 4 || u.Key != "e1" || u.Kind != driverprotocol.UsageRequest || u.Provider != "openai-codex" || u.Model != "gpt-6.1-sol" || u.Input != 74 || u.Output != 5 || u.CacheRead != 10 || u.CacheWrite != 2 || u.Reasoning != 3 || u.NativeCostMicroUSD != 198 || u.Timestamp.IsZero() {
		t.Fatalf("%+v %v", u, ok)
	}
	u, ok = UsageRecord(5, []byte(`{"type":"compaction","id":"c1","timestamp":"2026-12-01T10:00:00Z","usage":{"input":9,"output":1,"cacheRead":0,"cacheWrite":0}}`))
	if !ok || u.Kind != driverprotocol.UsageCompaction || u.Input != 9 || u.Model != "" {
		t.Fatalf("%+v %v", u, ok)
	}
	for name, line := range map[string]string{
		"user":      `{"type":"message","id":"u","message":{"role":"user","content":"x"}}`,
		"refused":   `{"type":"message","id":"e","message":{"role":"assistant","stopReason":"error","usage":{"input":0,"output":0}}}`,
		"no usage":  `{"type":"message","id":"e","message":{"role":"assistant"}}`,
		"malformed": `{"type":`,
		"tool":      `{"type":"message","id":"t","message":{"role":"toolResult","usage":{"input":5,"output":5}}}`,
	} {
		if u, ok := UsageRecord(1, []byte(line)); ok {
			t.Errorf("%s: %+v", name, u)
		}
	}
}

func TestInvokeAnswerReportsUsage(t *testing.T) {
	answer, err := invokeAnswer(`{"type":"session","version":3}
{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"x"}],"timestamp":1}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"A title"}],"provider":"openai-codex","model":"gpt-6.1-sol","usage":{"input":74,"output":5},"stopReason":"stop","timestamp":1}}
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"A title"}],"usage":{"input":74,"output":5}}}
`)
	if err != nil || answer.Text != "A title" || len(answer.Usage) != 1 || answer.Usage[0].Input != 74 || answer.Usage[0].Kind != driverprotocol.UsageInvocation || answer.Usage[0].Model != "gpt-6.1-sol" {
		t.Fatalf("%+v %v", answer, err)
	}
	if _, err := invokeAnswer(`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"no key"}}`); err == nil {
		t.Fatal("a failed reply is no answer")
	}
}
