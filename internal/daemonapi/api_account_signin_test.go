package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/encoding/protojson"
)

// fakeSignIns puts on the daemon's PATH a claude and a pi whose sign-ins
// behave as theirs do: a link, then a code pasted back (claude) or a
// device code to enter (pi).
func fakeSignIns(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	claude := `#!/bin/sh
case "$1 $2" in
"setup-token "*)
  [ -t 0 ] || { echo "needs a terminal"; exit 3; }
  printf 'Browser didn'"'"'t open? Use the URL below\nhttps://claude.ai/oauth/authorize?code=true&state=t\n\nPaste code here if prompted > '
  read code
  [ "$code" = "good-code" ] || { echo "OAuth error"; exit 1; }
  printf '\nLong-lived authentication token created\nsk-ant-oat01-%s0123456789abcdefghij\n' "$CLAUDE_CODE_SETUP_MARK"
  ;;
"auth login")
  printf 'If the browser didn'"'"'t open, visit:\nhttps://claude.ai/oauth/authorize?code=true&state=l\nPaste code here if prompted > '
  read code
  [ "$code" = "good-code" ] || exit 1
  touch "$CLAUDE_CONFIG_DIR/.signed-in"
  ;;
"auth status")
  [ -f "$CLAUDE_CONFIG_DIR/.signed-in" ] && echo '{"loggedIn": true}' || echo '{"loggedIn": false}'
  ;;
esac
`
	pi := `#!/bin/sh
[ -t 0 ] || { echo "requires an interactive terminal"; exit 3; }
echo "Open https://auth.openai.com/codex/device and enter code: AB12-CD34E"
echo "Waiting for authentication..."
sleep 1
printf '{"openai-codex":{"type":"oauth","refresh":"rt-fake-refresh-value","access":"at","expires":1}}' > "$PI_CODING_AGENT_DIR/auth.json"
`
	for name, script := range map[string]string{"claude": claude, "pi": pi} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_CODE_SETUP_MARK", "fakemark")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// waitSignIn follows a sign-in until it reaches a state.
func waitSignIn(t *testing.T, f *apitest.Fixture, id string, want v1.AccountSignInState) *v1.AccountSignIn {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	version := uint64(0)
	for time.Now().Before(deadline) {
		got := call(t, f.Clients.Accounts.GetAccountSignIn, &v1.GetAccountSignInRequest{Id: id, AfterVersion: version}).SignIn
		if got.State == want {
			return got
		}
		if got.State == v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_FAILED && want != got.State {
			t.Fatalf("sign-in failed: %s", got.Message)
		}
		version = got.Version
	}
	t.Fatalf("sign-in never reached %v", want)
	return nil
}

// A person signs an agent in from wherever their browser is: the daemon
// runs the agent's own sign-in, shows its link and device code, passes the
// code the provider's page gives back, and keeps the login as the
// account's credential. Nothing it returns carries the credential.
func TestAccountSignIns(t *testing.T) {
	fakeSignIns(t)
	f := apitest.New(t)
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "claude/vm"})
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "claude/host"})
	call(t, f.Clients.Accounts.PutAccount, &v1.PutAccountRequest{Account: "chatgpt/me"})

	// Claude's setup-token: a token for any placement, such as a VM.
	started := call(t, f.Clients.Accounts.StartAccountSignIn, &v1.StartAccountSignInRequest{Account: "claude/vm", Placement: "local", Method: v1.AccountSignInMethod_ACCOUNT_SIGN_IN_METHOD_TOKEN}).SignIn
	waiting := waitSignIn(t, f, started.Id, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_WAITING)
	for !waiting.AcceptsCode {
		waiting = call(t, f.Clients.Accounts.GetAccountSignIn, &v1.GetAccountSignInRequest{Id: started.Id, AfterVersion: waiting.Version}).SignIn
	}
	if waiting.Url != "https://claude.ai/oauth/authorize?code=true&state=t" || waiting.Driver != "claude" {
		t.Fatalf("waiting = %v", waiting)
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.AnswerAccountSignIn, &v1.AnswerAccountSignInRequest{Id: started.Id, Code: "two words"})
	call(t, f.Clients.Accounts.AnswerAccountSignIn, &v1.AnswerAccountSignInRequest{Id: started.Id, Code: "good-code"})
	done := waitSignIn(t, f, started.Id, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_DONE)
	if c := done.AccountAfter.GetCredentials(); len(c) != 1 || c[0].Kind != v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_TOKEN || !c[0].SecretSet || c[0].Secret != "acct-claude-vm-local" {
		t.Fatalf("token credential = %v", c)
	}
	if text, _ := protojson.Marshal(done); strings.Contains(string(text), "sk-ant-oat01") || strings.Contains(string(text), "good-code") {
		t.Fatalf("a sign-in returned a credential: %s", text)
	}

	// Claude's own login on the host, in a configuration directory of the
	// account's own; a wrong code fails it.
	started = call(t, f.Clients.Accounts.StartAccountSignIn, &v1.StartAccountSignInRequest{Account: "claude/host", Placement: "local"}).SignIn
	if started.Method != v1.AccountSignInMethod_ACCOUNT_SIGN_IN_METHOD_LOGIN {
		t.Fatalf("host method = %v", started.Method)
	}
	waiting = waitSignIn(t, f, started.Id, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_WAITING)
	for !waiting.AcceptsCode {
		waiting = call(t, f.Clients.Accounts.GetAccountSignIn, &v1.GetAccountSignInRequest{Id: started.Id, AfterVersion: waiting.Version}).SignIn
	}
	call(t, f.Clients.Accounts.AnswerAccountSignIn, &v1.AnswerAccountSignInRequest{Id: started.Id, Code: "good-code"})
	done = waitSignIn(t, f, started.Id, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_DONE)
	if c := done.AccountAfter.GetCredentials(); len(c) != 1 || c[0].Kind != v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_CONFIG_DIR || c[0].ConfigDir != filepath.Join(f.Paths.DataStateRoot, "accounts", "claude", "host") {
		t.Fatalf("login credential = %v", c)
	}
	failing := call(t, f.Clients.Accounts.StartAccountSignIn, &v1.StartAccountSignInRequest{Account: "claude/host", Placement: "local"}).SignIn
	waiting = waitSignIn(t, f, failing.Id, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_WAITING)
	for !waiting.AcceptsCode {
		waiting = call(t, f.Clients.Accounts.GetAccountSignIn, &v1.GetAccountSignInRequest{Id: failing.Id, AfterVersion: waiting.Version}).SignIn
	}
	call(t, f.Clients.Accounts.AnswerAccountSignIn, &v1.AnswerAccountSignInRequest{Id: failing.Id, Code: "bad-code"})
	waitSignIn(t, f, failing.Id, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_FAILED)

	// Pi's device sign-in: a link and a code to enter there, then the
	// login file, kept as Pi's login on the placement. The account is
	// Codex's too, so the sign-in names its harness.
	refused(t, connect.CodeInvalidArgument, f.Clients.Accounts.StartAccountSignIn, &v1.StartAccountSignInRequest{Account: "chatgpt/me", Placement: "local"})
	started = call(t, f.Clients.Accounts.StartAccountSignIn, &v1.StartAccountSignInRequest{Account: "chatgpt/me", Placement: "local", Driver: "pi"}).SignIn
	waiting = waitSignIn(t, f, started.Id, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_WAITING)
	if waiting.Url != "https://auth.openai.com/codex/device" || waiting.UserCode != "AB12-CD34E" || waiting.AcceptsCode {
		t.Fatalf("device sign-in = %v", waiting)
	}
	done = waitSignIn(t, f, started.Id, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_DONE)
	if c := done.AccountAfter.GetCredentials(); len(c) != 1 || c[0].Driver != "pi" || !c[0].LoginSet {
		t.Fatalf("pi login = %v", c)
	}

	// A cancelled sign-in stops.
	cancelled := call(t, f.Clients.Accounts.StartAccountSignIn, &v1.StartAccountSignInRequest{Account: "claude/vm", Placement: "local", Method: v1.AccountSignInMethod_ACCOUNT_SIGN_IN_METHOD_TOKEN}).SignIn
	if got := call(t, f.Clients.Accounts.CancelAccountSignIn, &v1.CancelAccountSignInRequest{Id: cancelled.Id}).SignIn; got.State != v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_CANCELLED {
		t.Fatalf("cancel = %v", got)
	}
	refused(t, connect.CodeNotFound, f.Clients.Accounts.GetAccountSignIn, &v1.GetAccountSignInRequest{Id: "01MA00000000000000000000NO"})
}
