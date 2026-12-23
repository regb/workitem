package processgroups

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.RunIsolatedTests(m.Run)) }

func start(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	return cmd
}

// A tracked process group is ended while a member it was recorded with still
// runs in it; a group whose recorded members are gone (its ID reused) is
// left alone.
func TestEndsOnlyItsOwnProcesses(t *testing.T) {
	dir := t.TempDir()
	tracked, other := start(t, "sleep", "60"), start(t, "sleep", "60")
	if err := Track(dir, tracked.Process.Pid); err != nil {
		t.Fatal(err)
	}
	groups, err := read(dir)
	if err != nil || len(groups) != 1 || groups[0].Members[0].PID != tracked.Process.Pid {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	// The other group is recorded with a start time it does not have, as if
	// its ID belonged to a process that ended.
	groups = append(groups, group{Group: other.Process.Pid, Members: []member{{PID: other.Process.Pid, Started: 1}}})
	data, _ := json.Marshal(groups)
	if err := os.WriteFile(filepath.Join(dir, groupsFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := End(t.Context(), dir); err != nil {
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
	if _, err := os.Stat(filepath.Join(dir, groupsFile)); !os.IsNotExist(err) {
		t.Fatalf("tracked groups were not forgotten: %v", err)
	}
}

// Once its exec exited, a group is tracked by what it left running, and
// forgotten when that is nothing.
func TestSettle(t *testing.T) {
	dir := t.TempDir()
	quiet, busy := start(t, "true"), start(t, "sh", "-c", "sleep 60 >/dev/null 2>&1 &")
	for _, cmd := range []*exec.Cmd{quiet, busy} {
		if err := Track(dir, cmd.Process.Pid); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		if err := Settle(dir, cmd.Process.Pid); err != nil {
			t.Fatal(err)
		}
	}
	groups, err := read(dir)
	if err != nil || len(groups) != 1 || groups[0].Group != busy.Process.Pid || len(groups[0].Members) != 1 || groups[0].Members[0].PID == busy.Process.Pid {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	if err := End(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	// Killed, it may await its reaping by init for a moment.
	for deadline := time.Now().Add(10 * time.Second); syscall.Kill(-busy.Process.Pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("what the exec left running still runs")
		}
	}
}
