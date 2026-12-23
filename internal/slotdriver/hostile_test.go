package slotdriver

import (
	"context"
	"encoding/json"
	"errors"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func responseClient(response string) Client {
	return Client{Driver: "hostile", Path: "/bin/sh", Args: []string{"-c", `printf '%s' "$RESPONSE"`, "sh"}, Env: append(os.Environ(), "RESPONSE="+response)}
}
func TestRejectsHostileResponses(t *testing.T) {
	for _, response := range []string{
		`{"protocol_version":1,"description":{"name":"old"}}`,
		`{"protocol_version":3,"description":{"name":"bad","kind":"host","capabilities":{}}}`,
		`{"protocol_version":3,"description":{"name":"bad","kind":"mystery","capabilities":{"isolation":"none"}}}`,
		`{"protocol_version":3,"description":{"name":"bad","kind":"host","capabilities":{"isolation":"mystery"}}}`,
		`{"protocol_version":3}`,
		`{"protocol_version":3,"description":{"name":"bad"}} {}`,
		`not json`,
	} {
		if _, err := responseClient(response).Describe(t.Context()); err == nil {
			t.Errorf("accepted %s", response)
		}
	}
	for _, response := range []string{
		`{"protocol_version":3,"slot":{"handle":null,"root":"/x","platform":{"os":"linux","arch":"arm64"}}}`,
		`{"protocol_version":3,"slot":{"handle":{},"root":"relative","platform":{"os":"linux","arch":"arm64"}}}`,
		`{"protocol_version":3,"slot":{"handle":{},"root":"/x\u0000bad","platform":{"os":"linux","arch":"arm64"}}}`,
		`{"protocol_version":3,"slot":{"handle":{},"root":"/x","platform":{}}}`,
		// The platform names a file of the host's: only wi's own.
		`{"protocol_version":3,"slot":{"handle":{},"root":"/x","platform":{"os":"x/../../a","arch":"arm64"}}}`,
		`{"protocol_version":3,"slot":{"handle":{},"root":"/x","platform":{"os":"linux","arch":"b/../../etc/passwd"}}}`,
		`{"protocol_version":3,"slot":{"handle":{},"root":"/x","platform":{"os":"plan9","arch":"amd64"}}}`,
	} {
		if _, err := responseClient(response).Create(t.Context(), slotprotocol.CreateRequest{SlotID: "s", Owner: "o"}); err == nil {
			t.Errorf("accepted %s", response)
		}
	}
	if _, err := responseClient(`{"protocol_version":3,"status":{"state":"invented"}}`).Status(t.Context(), []byte(`{}`)); err == nil {
		t.Fatal("accepted unknown status")
	}
}
func TestRejectsTruncatedControlResponse(t *testing.T) {
	c := Client{Driver: "hostile", Path: "/bin/sh", Args: []string{"-c", `printf '{"protocol_version":3,"description":{"name":"x","kind":"host","capabilities":{"isolation":"none"}}}'; head -c 4300000 /dev/zero | tr '\000' ' '`, "sh"}}
	if _, err := c.Describe(t.Context()); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized response = %v", err)
	}
}
func TestCommandValidationAndRequestSize(t *testing.T) {
	c := client(t)
	for _, req := range []slotprotocol.ExecRequest{
		{Argv: []string{"true"}, Env: map[string]string{"VALUE": strings.Repeat("x", slotprotocol.MaxRequest)}},
		{Argv: []string{"true", "bad\x00arg"}},
	} {
		if _, err := c.Command(t.Context(), json.RawMessage(`{}`), req); err == nil {
			t.Fatalf("accepted %+v", req.Argv)
		}
	}
	if _, err := c.Command(t.Context(), json.RawMessage(`{}`), slotprotocol.ExecRequest{Argv: []string{"true"}, Env: map[string]string{"VALUE": strings.Repeat("x", slotprotocol.MaxRequest)}}); err == nil || !strings.Contains(err.Error(), "environment or arguments are too large") {
		t.Fatalf("oversized request: %v", err)
	}
}

// An agent's environment is often larger in all than one environment variable
// may be (128 KiB on Linux). It reaches the process through the request
// descriptor, which the process in the slot does not inherit.
func TestExecPassesALargeEnvironment(t *testing.T) {
	c := client(t)
	s, err := c.Create(t.Context(), slotprotocol.CreateRequest{SlotID: "large", Owner: "o"})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"CLAUDE_SYSTEM_PROMPT": strings.Repeat("You are an agent. ", 6<<10)}
	for _, entry := range os.Environ() {
		if key, value, ok := strings.Cut(entry, "="); ok && key != "" && !strings.ContainsRune(key, '%') {
			env[key] = value
		}
	}
	for i := 0; i < 400; i++ {
		env["WI_TEST_VARIABLE_"+strconv.Itoa(i)] = strings.Repeat("v", 256)
	}
	var out strings.Builder
	code, err := c.Exec(t.Context(), s.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `printf '%s' "$CLAUDE_SYSTEM_PROMPT" | wc -c; printf '%s' "$WI_TEST_VARIABLE_399" | wc -c; if (true <&3) 2>/dev/null; then echo inherited; fi`}, Env: env}, slotprotocol.Stdio{Stdout: &out})
	if fields := strings.Fields(out.String()); err != nil || code != 0 || len(fields) != 2 || fields[0] != strconv.Itoa(18*(6<<10)) || fields[1] != "256" {
		t.Fatalf("exec = %d %v %q", code, err, out.String())
	}
}
func TestCommandCancellationKillsDriverDescendants(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	c := Client{Driver: "hostile", Path: "/bin/sh", Args: []string{"-c", `trap '' TERM; sleep 60 & echo $! > "$PIDFILE"; wait`, "sh"}, Env: append(os.Environ(), "PIDFILE="+pidfile)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd, err := c.Command(ctx, json.RawMessage(`{}`), slotprotocol.ExecRequest{Argv: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Cmd.Process.Pid, syscall.SIGKILL) })
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	pid := 0
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		data, _ := os.ReadFile(pidfile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		if pid > 0 {
			break
		}
	}
	if pid == 0 {
		t.Fatal("descendant did not start")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel timed out")
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if err != nil || strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
			return
		}
	}
	t.Fatalf("descendant %d survived cancellation", pid)
}
func TestExecAdapterPreservesStdioAndStatus(t *testing.T) {
	c := client(t)
	s, err := c.Create(t.Context(), slotprotocol.CreateRequest{SlotID: "exec", Owner: "o"})
	if err != nil {
		t.Fatal(err)
	}
	var out, stderr strings.Builder
	code, err := c.Exec(t.Context(), s.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `cat; printf err >&2; exit 7`}}, slotprotocol.Stdio{Stdin: strings.NewReader("in"), Stdout: &out, Stderr: &stderr})
	if err != nil || code != 7 || out.String() != "in" || stderr.String() != "err" {
		t.Fatalf("exec = %d %v %q %q", code, err, out.String(), stderr.String())
	}
}
