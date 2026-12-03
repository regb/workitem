package daemonapi_test

import (
	"context"
	"encoding/json"
	"sort"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// logAgentFailure runs before fixture cleanup, only on failure. Use a fresh,
// bounded context because the test's context may already be cancelled. Do not
// fail on diagnostic errors and hide the original failure.
func logAgentFailure(t testing.TB, f *apitest.Fixture, items ...string) {
	t.Helper()
	if !t.Failed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	wanted := make(map[string]bool, len(items))
	for _, item := range items {
		wanted[item] = true
		state, err := f.Clients.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: item}))
		if err != nil {
			t.Logf("diagnostic item %s: %v", item, err)
		} else {
			t.Logf("diagnostic item %s: %v", item, state.Msg)
		}
		agent, err := f.Clients.Agents.GetAgent(ctx, connect.NewRequest(&v1.GetAgentRequest{ItemId: item}))
		if err != nil {
			t.Logf("diagnostic agent %s: %v", item, err)
		} else {
			t.Logf("diagnostic agent %s: %v", item, agent.Msg)
		}
		history, err := f.Clients.Agents.GetHistory(ctx, connect.NewRequest(&v1.GetHistoryRequest{ItemId: item}))
		if err != nil {
			t.Logf("diagnostic history %s: %v", item, err)
			continue
		}
		messages := history.Msg.Messages
		t.Logf("diagnostic history %s: %d messages, last six follow", item, len(messages))
		if len(messages) > 6 {
			messages = messages[len(messages)-6:]
		}
		for _, message := range messages {
			t.Logf("diagnostic history %s: %v", item, message)
		}
	}
	// Held notices have no public API. Read this fixture's coordinator only
	// for failure evidence, never to drive or synchronize the test.
	held, err := f.Core().Database().ListProjection("held_notices")
	if err != nil {
		t.Logf("diagnostic held notices: %v", err)
		return
	}
	keys := make([]string, 0, len(held))
	for key := range held {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	count := 0
	for _, key := range keys {
		var notice struct {
			Sender   string `json:"sender"`
			Receiver string `json:"receiver"`
		}
		if err := json.Unmarshal(held[key], &notice); err != nil {
			t.Logf("diagnostic held notice %s: %s; error: %v", key, held[key], err)
			continue
		}
		if wanted[notice.Sender] || wanted[notice.Receiver] {
			count++
			t.Logf("diagnostic held notice %s: %s", key, held[key])
		}
	}
	t.Logf("diagnostic held notices: %d involving tested items", count)
}
