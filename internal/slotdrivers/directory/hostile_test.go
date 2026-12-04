package directory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

func fixture(t *testing.T) (Driver, json.RawMessage, slotprotocol.Slot) {
	t.Helper()
	d := Driver{}
	config, _ := json.Marshal(Config{Dir: filepath.Join(t.TempDir(), "metadata")})
	s, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: "slot-1", Owner: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	return d, config, s
}
func TestConfigRejectsTrailingJSON(t *testing.T) {
	for _, raw := range []string{`{"dir":"/tmp"} {}`, `{"dir":"/tmp"} garbage`, `{"dir":"/tmp\u0000x"}`, `null`, `{"dir":"/tmp","unknown":true}`} {
		if err := (Driver{}).ValidateConfig(t.Context(), json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
func TestHostCapabilities(t *testing.T) {
	d := (Driver{}).Describe()
	if d.Kind != "host" || d.Capabilities.Isolation != "none" || !d.Capabilities.Mount || !d.Capabilities.Sockets || d.Capabilities.TTY {
		t.Fatalf("description = %+v", d)
	}
}
func TestDirectCallsValidateRequests(t *testing.T) {
	d, config, s := fixture(t)
	for _, id := range []string{"../escape", "/escape", "a/b", "..", ""} {
		if _, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: id, Owner: "o"}); err == nil {
			t.Errorf("created %q", id)
		}
	}
	if _, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: "other", Owner: ""}); err == nil {
		t.Fatal("accepted empty owner")
	}
	if _, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: "other", Owner: "o", Mounts: []slotprotocol.Mount{{Path: "/tmp", ReadOnly: true}}}); err == nil {
		t.Fatal("claimed read-only enforcement")
	}
	for _, request := range []slotprotocol.ExecRequest{{}, {Argv: []string{"true"}, TTY: true}, {Argv: []string{"true"}, Env: map[string]string{"A=B": "c"}}} {
		if _, err := d.Exec(t.Context(), config, s.Handle, request, slotprotocol.Stdio{}); err == nil {
			t.Fatalf("accepted %+v", request)
		}
	}
	if _, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: s.SlotID, Owner: "someone-else"}); err == nil {
		t.Fatal("reassigned ownership")
	}
	for _, h := range []string{`null`, `{"slot":"../escape"}`, `{"slot":"slot-1","extra":true}`, `{"slot":"/tmp"}`} {
		raw := json.RawMessage(h)
		if _, err := d.Status(t.Context(), config, raw); err == nil {
			t.Errorf("status accepted %s", h)
		}
		if err := d.Start(t.Context(), config, raw); err == nil {
			t.Errorf("start accepted %s", h)
		}
		if err := d.Stop(t.Context(), config, raw); err == nil {
			t.Errorf("stop accepted %s", h)
		}
		if err := d.Destroy(t.Context(), config, raw); err == nil {
			t.Errorf("destroy accepted %s", h)
		}
		if _, err := d.Exec(t.Context(), config, raw, slotprotocol.ExecRequest{Argv: []string{"true"}}, slotprotocol.Stdio{}); err == nil {
			t.Errorf("exec accepted %s", h)
		}
	}
}
func TestMetadataSymlinksCannotEscape(t *testing.T) {
	d, config, s := fixture(t)
	var c Config
	_ = json.Unmarshal(config, &c)
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "slot.json")
	content := `{"owner":"victim","labels":{}}`
	if err := os.WriteFile(sentinel, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(c.Dir, "escape")); err != nil {
		t.Fatal(err)
	}
	h := json.RawMessage(`{"slot":"escape"}`)
	if _, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: "escape", Owner: "victim"}); err == nil {
		t.Fatal("create followed a slot symlink")
	}
	if _, err := d.Status(t.Context(), config, h); err == nil {
		t.Fatal("status followed a slot symlink")
	}
	if err := d.Destroy(t.Context(), config, h); err == nil {
		t.Fatal("destroy followed a slot symlink")
	}
	// Record and temporary-file links must not be followed either.
	record := filepath.Join(c.Dir, s.SlotID, "slot.json")
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sentinel, record); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(t.Context(), config, s.Handle); err == nil {
		t.Fatal("stop followed a record symlink")
	}
	if _, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: s.SlotID, Owner: "victim"}); err == nil {
		t.Fatal("create followed a record symlink")
	}
	if err := d.Destroy(t.Context(), config, s.Handle); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(sentinel)
	if err != nil || string(got) != content {
		t.Fatalf("outside metadata changed: %q %v", got, err)
	}
}
func TestRootSymlinkAndMalformedRecord(t *testing.T) {
	d, config, s := fixture(t)
	var c Config
	_ = json.Unmarshal(config, &c)
	if err := os.Remove(s.Root); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, s.Root); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: s.SlotID, Owner: "owner"}); err == nil {
		t.Fatal("accepted a root symlink")
	}
	path := filepath.Join(c.Dir, s.SlotID, "slot.json")
	if err := os.WriteFile(path, []byte(`{"owner":`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Status(t.Context(), config, s.Handle); err == nil {
		t.Fatal("accepted interrupted metadata")
	}
	if _, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: s.SlotID, Owner: "owner"}); err == nil {
		t.Fatal("silently replaced interrupted metadata")
	}
}
func TestDestroyPreservesSharedWorktree(t *testing.T) {
	d, config, s := fixture(t)
	worktree := t.TempDir()
	file := filepath.Join(worktree, "tracked")
	var out bytes.Buffer
	code, err := d.Exec(t.Context(), config, s.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `printf shared > tracked; pwd`}, Dir: worktree}, slotprotocol.Stdio{Stdout: &out})
	canonical, _ := filepath.EvalSymlinks(worktree)
	if err != nil || code != 0 || strings.TrimSpace(out.String()) != canonical {
		t.Fatalf("exec = %d %v %q", code, err, out.String())
	}
	if err = d.Destroy(t.Context(), config, s.Handle); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "shared" {
		t.Fatalf("shared checkout changed: %q %v", data, err)
	}
}
func TestConcurrentCreateIsIdempotent(t *testing.T) {
	d, config, s := fixture(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := d.Create(t.Context(), config, slotprotocol.CreateRequest{SlotID: s.SlotID, Owner: "owner"})
			if err != nil || got.Root != s.Root {
				t.Errorf("create = %+v %v", got, err)
			}
		}()
	}
	wg.Wait()
}
func processGone(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	// A dead orphan can remain a zombie until the test machine's init reaps it.
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err != nil || strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}
func waitGone(t *testing.T, pid int) {
	t.Helper()
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if processGone(pid) {
			return
		}
	}
	t.Fatalf("process %d remains alive", pid)
}
func TestExecArgv0AndStopDescendants(t *testing.T) {
	d, config, s := fixture(t)
	var out bytes.Buffer
	code, err := d.Exec(t.Context(), config, s.Handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `printf '%s\n' "$0"; sleep 60 & echo $!`}, Argv0: "-slot-shell", StopProcessGroup: true}, slotprotocol.Stdio{Stdout: &out})
	if err != nil || code != 0 {
		t.Fatalf("exec = %d %v", code, err)
	}
	lines := strings.Fields(out.String())
	if len(lines) != 2 || lines[0] != "-slot-shell" {
		t.Fatalf("output = %q", out.String())
	}
	pid, err := strconv.Atoi(lines[1])
	if err != nil {
		t.Fatal(err)
	}
	waitGone(t, pid)
}
func TestCancellationEscalatesForWholeProcessGroup(t *testing.T) {
	d, config, s := fixture(t)
	pidfile := filepath.Join(s.Root, "pid")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := d.Exec(ctx, config, s.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `trap '' TERM; echo $$ > "$1"; exec sleep 60`, "sh", pidfile}}, slotprotocol.Stdio{})
		done <- err
	}()
	var pid int
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		data, _ := os.ReadFile(pidfile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		if pid > 0 {
			break
		}
	}
	if pid == 0 {
		t.Fatal("process did not start")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel = %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("cancel timed out")
	}
	waitGone(t, pid)
}
