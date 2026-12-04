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
		`{"protocol_version":2,"description":{"name":"bad","kind":"host","capabilities":{}}}`,
		`{"protocol_version":2,"description":{"name":"bad","kind":"mystery","capabilities":{"isolation":"none"}}}`,
		`{"protocol_version":2,"description":{"name":"bad","kind":"host","capabilities":{"isolation":"mystery"}}}`,
		`{"protocol_version":2}`,
		`{"protocol_version":2,"description":{"name":"bad"}} {}`,
		`not json`,
	} {
		if _, err := responseClient(response).Describe(t.Context()); err == nil {
			t.Errorf("accepted %s", response)
		}
	}
	for _, response := range []string{
		`{"protocol_version":2,"slot":{"handle":null,"root":"/x","platform":{"os":"linux","arch":"arm64"}}}`,
		`{"protocol_version":2,"slot":{"handle":{},"root":"relative","platform":{"os":"linux","arch":"arm64"}}}`,
		`{"protocol_version":2,"slot":{"handle":{},"root":"/x\u0000bad","platform":{"os":"linux","arch":"arm64"}}}`,
		`{"protocol_version":2,"slot":{"handle":{},"root":"/x","platform":{}}}`,
	} {
		if _, err := responseClient(response).Create(t.Context(), slotprotocol.CreateRequest{SlotID: "s", Owner: "o"}); err == nil {
			t.Errorf("accepted %s", response)
		}
	}
	if _, err := responseClient(`{"protocol_version":2,"status":{"state":"invented"}}`).Status(t.Context(), []byte(`{}`)); err == nil {
		t.Fatal("accepted unknown status")
	}
}
func TestRejectsTruncatedControlResponse(t *testing.T) {
	c := Client{Driver: "hostile", Path: "/bin/sh", Args: []string{"-c", `printf '{"protocol_version":2,"description":{"name":"x","kind":"host","capabilities":{"isolation":"none"}}}'; head -c 4300000 /dev/zero | tr '\000' ' '`, "sh"}}
	if _, err := c.Describe(t.Context()); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized response = %v", err)
	}
}
func TestCommandValidationAndEnvironment(t *testing.T) {
	c := client(t)
	c.Env = append(c.Env, slotprotocol.RequestEnv+"=stale")
	for _, req := range []slotprotocol.ExecRequest{
		{Argv: []string{"true"}, Env: map[string]string{"VALUE": strings.Repeat("x", slotprotocol.MaxExecRequest)}},
		{Argv: []string{"true", "bad\x00arg"}},
	} {
		if _, err := c.Command(t.Context(), json.RawMessage(`{}`), req); err == nil {
			t.Fatalf("accepted %+v", req.Argv)
		}
	}
	cmd, err := c.Command(t.Context(), json.RawMessage(`{}`), slotprotocol.ExecRequest{Argv: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, env := range cmd.Env {
		if strings.HasPrefix(env, slotprotocol.RequestEnv+"=") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("request environment entries = %d", count)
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
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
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
