package testutil

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/regb/workitem/internal/privateprocess"
	"github.com/regb/workitem/internal/process"
)

func TestSweepStaleRootsStopsAKilledRunsProcesses(t *testing.T) {
	parent := ShortTempDir(t)
	root := func(name, supervisor string) string {
		dir := filepath.Join(parent, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if supervisor != "" {
			if err := os.WriteFile(filepath.Join(dir, supervisorFile), []byte(supervisor), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	// A supervisor that has exited, as a killed run's has.
	gone := exec.Command("/usr/bin/true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	stale := root("wi-tests-stale", fmt.Sprintf("%d 1\n", gone.Process.Pid))
	self, err := process.New().Info(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	live := root("wi-tests-live", fmt.Sprintf("%d %d\n", os.Getpid(), self.StartTime))
	starting := root("wi-tests-starting", "")

	// The killed run's daemon, running an executable of its root.
	sleeper := filepath.Join(stale, "sleep")
	if err := privateprocess.CopyExecutable("/bin/sleep", sleeper); err != nil {
		t.Fatal(err)
	}
	leaked := exec.Command(sleeper, "600")
	if err := leaked.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = leaked.Wait(); close(exited) }()
	t.Cleanup(func() { _ = leaked.Process.Kill() })

	// And its tmux server, which runs the system's tmux.
	var socket string
	if _, err := exec.LookPath("tmux"); err == nil {
		dir := filepath.Join(stale, "tmux", fmt.Sprintf("tmux-%d", os.Getuid()))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		socket = filepath.Join(dir, "default")
		start := exec.Command("tmux", "-S", socket, "-f", "/dev/null", "new-session", "-d", "sleep 600")
		start.Env = withoutTmux(os.Environ())
		if out, err := start.CombinedOutput(); err != nil {
			t.Fatalf("start tmux: %v\n%s", err, out)
		}
		t.Cleanup(func() {
			stop := exec.Command("tmux", "-S", socket, "kill-server")
			stop.Env = withoutTmux(os.Environ())
			_ = stop.Run()
		})
	}

	SweepStaleRoots(parent, io.Discard)

	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the stale root's process still runs")
	}
	if socket != "" {
		check := exec.Command("tmux", "-S", socket, "has-session")
		check.Env = withoutTmux(os.Environ())
		if check.Run() == nil {
			t.Fatal("the stale root's tmux server still runs")
		}
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale root survived: %v", err)
	}
	for _, dir := range []string{live, starting} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("swept %s: %v", dir, err)
		}
	}
}
