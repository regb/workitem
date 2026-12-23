package sandbox

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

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
