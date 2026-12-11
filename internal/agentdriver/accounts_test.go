package agentdriver_test

import (
	"testing"

	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/agentdriver/claude"
)

func TestClaudeReadsTheManagedConfigVariable(t *testing.T) {
	if agentdriver.ManagedConfigVariable != claude.AccountConfigVariable {
		t.Fatalf("wi sets %s, and the Claude driver reads %s", agentdriver.ManagedConfigVariable, claude.AccountConfigVariable)
	}
	support, ok := agentdriver.Accounts("claude")
	if !ok || support.Provider != "claude" || support.TokenVariable != "CLAUDE_CODE_OAUTH_TOKEN" || support.ConfigDirVariable != "CLAUDE_CONFIG_DIR" {
		t.Fatalf("claude account support = %+v, %v", support, ok)
	}
	if _, ok := agentdriver.Accounts("pi"); ok {
		t.Fatal("pi does not support accounts yet")
	}
}
