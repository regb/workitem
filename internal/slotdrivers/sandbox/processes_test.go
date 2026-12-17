package sandbox

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// A tracked process group is ended while a member it was tracked with still
// runs in it; a group whose recorded members are gone (its ID reused) is
// left alone.
func TestTrackedGroupsEndOnlyTheirOwnProcesses(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command("sleep", "60")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd
	}
	tracked, other := start(), start()
	if err := trackGroup(ctx, state, tracked.Process.Pid); err != nil {
		t.Fatal(err)
	}
	// The other group is recorded with a start time it does not have, as
	// if its ID belonged to a process that ended.
	groups, err := readGroups(state)
	if err != nil || len(groups) != 1 || groups[0].Members[0].PID != tracked.Process.Pid {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	groups = append(groups, trackedGroup{Group: other.Process.Pid, Members: []groupMember{{PID: other.Process.Pid, Start: "Thu Jan  1 00:00:00 1970"}}})
	data, _ := json.Marshal(groups)
	if err := os.WriteFile(filepath.Join(state, groupsFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := endGroups(ctx, state); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- tracked.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the tracked group still runs")
	}
	if err := syscall.Kill(other.Process.Pid, 0); err != nil {
		t.Fatalf("a group with a reused ID was signalled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, groupsFile)); !os.IsNotExist(err) {
		t.Fatalf("tracked groups were not forgotten: %v", err)
	}
}

// A background process an exec leaves running in a sandbox ends when the
// slot is stopped, so that a warm slot's next claim finds nothing running.
func TestSeatbeltStopEndsWhatExecsLeftRunning(t *testing.T) {
	requireSeatbelt(t)
	d, raw, handle, root := seatbeltSlot(t, Config{Network: NetworkNone})
	pidFile := filepath.Join(root, "tmp", "pid")
	if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", `sleep 300 >/dev/null 2>&1 </dev/null & echo $! > "$0"`, pidFile}}); code != 0 {
		t.Fatalf("start a background process: %d %q", code, out)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the background process is not running: %v", err)
	}
	if err := d.Stop(t.Context(), raw, handle); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatal("the background process outlived the slot's stop")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
