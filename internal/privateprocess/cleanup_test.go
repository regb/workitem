package privateprocess_test

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/regb/workitem/internal/privateprocess"
	"github.com/regb/workitem/internal/process"
	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.RunIsolatedTests(m.Run)) }

func TestCleanupHelper(t *testing.T) {
	mode := os.Getenv("PRIVATE_PROCESS_HELPER")
	if mode == "" {
		return
	}
	if mode == "respawn" {
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		ready := os.Getenv("PRIVATE_PROCESS_READY")
		if err := os.WriteFile(ready, []byte("ready"), 0600); err != nil {
			panic(err)
		}
		<-term
		self, _ := os.Executable()
		child := exec.Command(self, "-test.run=^TestCleanupHelper$")
		child.Env = append(os.Environ(), "PRIVATE_PROCESS_HELPER=child", "PRIVATE_PROCESS_READY="+ready+".spawned")
		if err := child.Start(); err != nil {
			panic(err)
		}
		for {
			if _, err := os.Stat(ready + ".spawned"); err == nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	signal.Ignore(syscall.SIGTERM)
	if mode == "parent" {
		// This executable is outside the private root. Only the observed
		// parent-child relationship authorizes cleanup of this child.
		child := exec.Command(os.Getenv("PRIVATE_PROCESS_TEST_BINARY"), "-test.run=^TestCleanupHelper$")
		child.Env = append(os.Environ(), "PRIVATE_PROCESS_HELPER=child")
		if err := child.Start(); err != nil {
			panic(err)
		}
	} else {
		if err := os.WriteFile(os.Getenv("PRIVATE_PROCESS_READY"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			panic(err)
		}
	}
	for {
		time.Sleep(time.Hour)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupPrivateExecutableAndDescendantsOnly(t *testing.T) {
	root := testutil.ShortTempDir(t)
	other := testutil.ShortTempDir(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "private helper with spaces")
	copyFile(t, self, binary)
	ready := filepath.Join(other, "child-ready")
	parent := exec.Command(binary, "-test.run=^TestCleanupHelper$")
	// argv[0] is deliberately false. Selection must use the kernel path.
	parent.Args[0] = "/shared/wi"
	parent.Env = append(os.Environ(), "PRIVATE_PROCESS_HELPER=parent", "PRIVATE_PROCESS_TEST_BINARY="+self, "PRIVATE_PROCESS_READY="+ready)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Process.Kill(); _ = parent.Wait() })
	var childPID int
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		// The file can exist before the child has written its PID.
		if content, err := os.ReadFile(ready); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(content))); err == nil && pid > 0 {
				childPID = pid
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if childPID == 0 {
		t.Fatal("child did not become ready")
	}
	childInfo, err := process.New().Info(childPID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if current, err := process.New().Info(childPID); err == nil && current.StartedAs(childInfo.StartTime) {
			_ = syscall.Kill(childPID, syscall.SIGKILL)
		}
	})
	// A different process merely mentioning our private path is not ours.
	outsider := exec.Command(self, "-test.run=^TestCleanupHelper$")
	outsider.Args[0] = binary
	outsider.Env = append(os.Environ(), "PRIVATE_PROCESS_HELPER=child", "PRIVATE_PROCESS_READY="+filepath.Join(other, "outside-ready"))
	if err := outsider.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outsider.Process.Kill(); _ = outsider.Wait() })
	var report bytes.Buffer
	if err := privateprocess.Cleanup(root, &report); err != nil {
		t.Fatal(err)
	}
	t.Log(report.String())
	if report.Len() == 0 {
		t.Fatal("leak cleanup was not reported")
	}
	for _, pid := range []int{parent.Process.Pid, childPID} {
		if process.New().Alive(pid) {
			info, _ := process.New().Info(pid)
			exe, _ := process.New().Executable(pid)
			t.Fatalf("private process %d survived: %+v exe=%q", pid, info, exe)
		}
	}
	if !process.New().Alive(outsider.Process.Pid) {
		t.Fatal("cleanup touched an unrelated process")
	}
	if err := privateprocess.Cleanup(root, &report); err != nil {
		t.Fatalf("repeated cleanup: %v", err)
	}
}

func TestCleanupRescansForLatePrivateHosts(t *testing.T) {
	root := testutil.ShortTempDir(t)
	self, _ := os.Executable()
	binary := filepath.Join(root, "host")
	copyFile(t, self, binary)
	ready := filepath.Join(root, "ready")
	parent := exec.Command(binary, "-test.run=^TestCleanupHelper$")
	parent.Env = append(os.Environ(), "PRIVATE_PROCESS_HELPER=respawn", "PRIVATE_PROCESS_READY="+ready)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Process.Kill(); _ = parent.Wait() })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("host did not become ready")
		}
		time.Sleep(time.Millisecond)
	}
	if err := privateprocess.Cleanup(root, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(ready + ".spawned")
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(string(data))
	if pid <= 0 || process.New().Alive(pid) {
		t.Fatalf("late private host %d survived", pid)
	}
}

func TestCleanupTestReapsExternalHelper(t *testing.T) {
	root := testutil.ShortTempDir(t)
	child := exec.Command("/bin/sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	var report bytes.Buffer
	if err := privateprocess.CleanupTest(root, &report); err != nil {
		t.Fatal(err)
	}
	if process.New().Alive(child.Process.Pid) {
		t.Fatal("external test helper survived TestMain cleanup")
	}
	if report.Len() == 0 {
		t.Fatal("external helper cleanup was not reported")
	}
}

func TestCleanupIgnoresSymlinkToSharedExecutable(t *testing.T) {
	root := testutil.ShortTempDir(t)
	link := filepath.Join(root, "sleep")
	if err := os.Symlink("/bin/sleep", link); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(link, "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if err := privateprocess.Cleanup(root, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !process.New().Alive(child.Process.Pid) {
		t.Fatal("cleanup selected a shared executable through a private symlink")
	}
}

func TestCleanupRejectsUnsafeRoots(t *testing.T) {
	for _, root := range []string{"", ".", "/"} {
		if err := privateprocess.Cleanup(root, io.Discard); err == nil {
			t.Fatalf("accepted unsafe root %q", root)
		}
	}
}
