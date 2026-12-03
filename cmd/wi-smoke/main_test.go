package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/privateprocess"
	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.RunIsolatedTests(m.Run)) }

func TestSmokeSignalHelper(t *testing.T) {
	if os.Getenv("SMOKE_SIGNAL_HELPER") != "1" {
		return
	}
	os.Exit(runInRoot(os.Getenv("SMOKE_HELPER_ROOT"), os.Getenv("SMOKE_HELPER_BIN"), []string{"sh", "-c", `wi daemon start && echo ready > "$1" && exec sleep 60`, "sh", os.Getenv("SMOKE_HELPER_READY")}))
}

func TestSmokeCleansDaemonOnSignal(t *testing.T) {
	if testing.Short() {
		t.Skip("builds real wi")
	}
	binaries := apitest.Build(t)
	root := testutil.ShortTempDir(t)
	ready := filepath.Join(testutil.ShortTempDir(t), "ready")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestSmokeSignalHelper$")
	cmd.Env = append(os.Environ(), "SMOKE_SIGNAL_HELPER=1", "SMOKE_HELPER_ROOT="+root, "SMOKE_HELPER_BIN="+filepath.Dir(binaries.Wi), "SMOKE_HELPER_READY="+ready)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatal("smoke helper did not become ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("signalled command unexpectedly succeeded")
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("signalled smoke root survived: %v", err)
	}
}

func TestSmokeCleansDaemonOnCommandFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("builds real wi")
	}
	binaries := apitest.Build(t)
	root := testutil.ShortTempDir(t)
	// Start a real daemon and headless host with the fake driver, then fail
	// the smoke command. No installed agent or tmux server is needed.
	script := `
set -eu
mkdir -p "$XDG_CONFIG_HOME/wi" "$HOME/source"
printf '[drivers.pi]\ncommand = "%s"\n' "$1" > "$XDG_CONFIG_HOME/wi/config.toml"
git -C "$HOME/source" init -b main
git -C "$HOME/source" -c user.name=Smoke -c user.email=smoke@example.invalid commit --allow-empty -m initial
wi daemon start
wi repo add smoke --from "$HOME/source" --local
wi new --repo smoke --title Smoke --start --agent-mode headless --prompt hello
exit 7
`
	if code := runInRoot(root, filepath.Dir(binaries.Wi), []string{"sh", "-c", script, "sh", binaries.Driver}); code != 7 {
		t.Fatalf("command exit code = %d, want 7", code)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("smoke root survived: %v", err)
	}
}

func TestSmokeCleanupDoesNotStopAnotherInvocation(t *testing.T) {
	if testing.Short() {
		t.Skip("builds real wi")
	}
	binaries := apitest.Build(t)
	other := testutil.ShortTempDir(t)
	otherBin := filepath.Join(other, "bin")
	if err := os.Mkdir(otherBin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := privateprocess.CopyExecutable(binaries.Wi, filepath.Join(otherBin, "wi")); err != nil {
		t.Fatal(err)
	}
	env := privateprocess.Environment(os.Environ(), other)
	runOther := func(args ...string) {
		t.Helper()
		cmd := exec.Command(filepath.Join(otherBin, "wi"), args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("other daemon: %v %s", err, out)
		}
	}
	runOther("daemon", "start")
	t.Cleanup(func() {
		if err := privateprocess.Cleanup(other, io.Discard); err != nil {
			t.Error(err)
		}
	})
	root := testutil.ShortTempDir(t)
	if code := runInRoot(root, filepath.Dir(binaries.Wi), []string{"sh", "-c", "test -z \"$WI_ID$WI_DAEMON_SOCKET$WI_ITEM_CREDENTIAL_FILE\""}); code != 0 {
		t.Fatalf("empty smoke command: %d", code)
	}
	if _, err := os.Stat(filepath.Join(otherBin, "wi")); err != nil {
		t.Fatal("smoke cleanup removed another invocation's binary:", err)
	}
	runOther("daemon", "status")
}
