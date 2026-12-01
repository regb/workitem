package claude

import (
	"context"
	"testing"

	protocol "github.com/regb/workitem/agentdriver/protocol"
)

// usageLimitReply is the synthetic reply Claude Code writes when the API
// refuses a turn for a usage limit.
const usageLimitReply = `{"type":"assistant","uuid":"limit","parentUuid":"u","isApiErrorMessage":true,"error":"rate_limit","timestamp":"2026-10-22T09:23:50.199Z","message":{"role":"assistant","model":"<synthetic>","stop_reason":"stop_sequence","content":[{"type":"text","text":"You've hit your usage limit · resets 2am"}]}}`

func TestAUsageLimitEndsTheTurnWithItsReason(t *testing.T) {
	fact, valid := summarize(7, []byte(usageLimitReply))
	if !valid || !fact.Terminal || !fact.Failed || fact.StopReason != "usage_limit" || fact.UsageProvider != "claude" {
		t.Fatalf("fact=%+v valid=%v", fact, valid)
	}
	if reason := settledReason(protocol.EventAgentSettled, true, settleReason(fact)); reason != "usage_limit" || reasonUsageProvider(reason) != "claude" {
		t.Fatalf("settlement reason %q", reason)
	}
	if protocol.RuntimeReasonText("usage_limit") == "" {
		t.Fatal("usage_limit has no reason text")
	}
	// Other API errors keep failing without the usage limit reason.
	other, _ := summarize(8, []byte(`{"type":"assistant","uuid":"x","isApiErrorMessage":true,"error":"server_error","message":{"role":"assistant","content":[]}}`))
	if !other.Failed || other.StopReason == "usage_limit" || other.UsageProvider != "" {
		t.Fatalf("server error fact=%+v", other)
	}
}

func TestHistoryMarksHarnessReplies(t *testing.T) {
	path := historyFixture(t, `{"type":"user","uuid":"u","parentUuid":null,"message":{"content":"task"}}`, usageLimitReply)
	page, err := ReadHistoryPage(context.Background(), path, "", "")
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	if page.Messages[0].Error || !page.Messages[1].Error || page.Messages[1].Text() == "" || page.Messages[1].UsageProvider != "claude" || page.Messages[0].UsageProvider != "" {
		t.Fatalf("messages=%+v", page.Messages)
	}
}

// A system api_error record carries the error's details as an object, not a
// code: the transcript still reads, and the replies around it show.
func TestStructuredSystemErrorsDoNotBreakTheTranscript(t *testing.T) {
	systemError := `{"type":"system","subtype":"api_error","uuid":"e","parentUuid":"u","timestamp":"2026-12-01T19:34:18Z","level":"error","error":{"status":529,"error":{"type":"overloaded_error","message":"Overloaded"}},"retryInMs":1000,"retryAttempt":1}`
	reply := `{"type":"assistant","uuid":"a","parentUuid":"e","timestamp":"2026-12-01T19:34:31Z","message":{"role":"assistant","content":[{"type":"text","text":"Done."}]}}`
	if fact, valid := summarize(3, []byte(systemError)); valid && fact.Terminal {
		t.Fatalf("a retried API error ended the turn: %+v", fact)
	}
	path := historyFixture(t, `{"type":"user","uuid":"u","parentUuid":null,"message":{"content":"task"}}`, systemError, reply)
	page, err := ReadHistoryPage(context.Background(), path, "", "")
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if n := len(page.Messages); n < 2 || page.Messages[n-1].Text() != "Done." {
		t.Fatalf("messages=%+v", page.Messages)
	}
	if fact, valid := summarize(4, []byte(reply)); !valid || fact.Failed {
		t.Fatalf("reply fact=%+v valid=%v", fact, valid)
	}
}
