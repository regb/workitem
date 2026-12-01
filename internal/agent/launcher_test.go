package agent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunIsolatedTests(m.Run))
}

// A host the launcher started is reaped when it exits: the launching process
// stays its parent, and must not keep it as a zombie. A zombie still answers
// signal 0; a reaped process is gone.
func TestLaunchedHostsAreReapedWhenTheyExit(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	pid, err := ExecLauncher{}.Start(LaunchSpec{Path: sh, Args: []string{"-c", "exit 0"}, CWD: t.TempDir(), LogPath: filepath.Join(t.TempDir(), "host.log")})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("host %d exited but was not reaped (signal 0: %v)", pid, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
