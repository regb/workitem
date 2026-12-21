package process

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// psInfo reads a process with ps as wi did before it read the kernel: in the
// given environment, hashing the five words of lstart.
func psInfo(t *testing.T, pid int, environment ...string) (Info, string) {
	t.Helper()
	command := exec.Command("/bin/ps", "-o", "pid=,ppid=,pgid=,state=,lstart=,comm=,args=", "-p", strconv.Itoa(pid))
	command.Env = append(os.Environ(), environment...)
	out, err := command.Output()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		// The macOS Nix sandbox does not allow running the setuid ps.
		t.Skipf("ps cannot run here: %v", err)
	}
	if err != nil {
		t.Fatalf("ps %d: %v", pid, err)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 10 {
		t.Fatalf("ps %d: %q", pid, out)
	}
	ppid, _ := strconv.Atoi(fields[1])
	pgrp, _ := strconv.Atoi(fields[2])
	args := fields[10:]
	if len(args) == 0 {
		args = fields[9:10]
	}
	return Info{
		PID: pid, PPID: ppid, PGRP: pgrp, State: fields[3][:1],
		StartTime: startIdentity(strings.Join(fields[4:9], " ")),
		Command:   filepath.Base(fields[9]), Cmdline: args,
	}, fields[9]
}

func startChild(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	child := exec.Command(name, args...)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	return child
}

func readBoth(t *testing.T, pid int, environment ...string) (Info, Info) {
	t.Helper()
	got, err := New().Info(pid)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := psInfo(t, pid, append([]string{"LC_ALL=C"}, environment...)...)
	return got, want
}

// The kernel read must give the identity ps gave, or every runtime recorded
// before would look like another process.
func TestDarwinKernelReadMatchesPS(t *testing.T) {
	self, want := readBoth(t, os.Getpid())
	// ps prints comm as a path truncated to 16 bytes; this test binary's
	// path is longer, so only the child below compares commands.
	if self.StartTime == 0 || self.StartTime != want.StartTime || self.PPID != want.PPID || self.PGRP != want.PGRP {
		t.Fatalf("self: kernel=%+v ps=%+v", self, want)
	}
	if strings.Join(self.Cmdline, " ") != strings.Join(os.Args, " ") {
		t.Fatalf("self command line = %q, want %q", self.Cmdline, os.Args)
	}
	snapshot, err := New().Snapshot().Info(os.Getpid())
	if err != nil || snapshot.StartTime != self.StartTime || strings.Join(snapshot.Cmdline, " ") != strings.Join(self.Cmdline, " ") {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}

	child := startChild(t, "/bin/sleep", "30")
	got, want := readBoth(t, child.Process.Pid)
	if got.StartTime != want.StartTime || got.PPID != os.Getpid() || got.PPID != want.PPID || got.PGRP != want.PGRP || got.Command != "sleep" || got.Command != want.Command || got.State == "Z" {
		t.Fatalf("child: kernel=%+v ps=%+v", got, want)
	}
	list, err := New().List()
	if err != nil || list[child.Process.Pid].StartTime != want.StartTime {
		t.Fatalf("list entry = %+v err=%v", list[child.Process.Pid], err)
	}
	if found, ok, err := New().FindDescendant(os.Getpid(), []string{"sleep"}); err != nil || !ok || found.PID != child.Process.Pid || len(found.Cmdline) != 2 {
		t.Fatalf("descendant=%+v ok=%v err=%v", found, ok, err)
	}
	// ps split arguments on spaces; the kernel keeps them whole.
	named := exec.Command("/bin/sleep", "30")
	named.Args[0] = "named sleep"
	if err := named.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = named.Process.Kill(); _ = named.Wait() }()
	if got, err := New().Info(named.Process.Pid); err != nil || strings.Join(got.Cmdline, "|") != "named sleep|30" || got.Command != "sleep" {
		t.Fatalf("named child = %+v err=%v", got, err)
	}
}

func TestDarwinStatesMatchPS(t *testing.T) {
	stopped := startChild(t, "/bin/sleep", "30")
	if err := stopped.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { got, _ := New().Info(stopped.Process.Pid); return got.State == "T" })
	if got, want := readBoth(t, stopped.Process.Pid); got.State != "T" || want.State != "T" {
		t.Fatalf("stopped: kernel=%q ps=%q", got.State, want.State)
	}

	exited := exec.Command("/usr/bin/true")
	if err := exited.Start(); err != nil {
		t.Fatal(err)
	}
	pid := exited.Process.Pid
	defer exited.Wait()
	// Unreaped, it stays a zombie.
	waitFor(t, func() bool { got, _ := New().Info(pid); return got.State == "Z" })
	got, want := readBoth(t, pid)
	if got.State != "Z" || want.State != "Z" || got.StartTime != want.StartTime || New().Alive(pid) {
		t.Fatalf("zombie: kernel=%+v ps=%+v", got, want)
	}
	if _, err := New().Info(1 << 22); !os.IsNotExist(err) {
		t.Fatalf("missing process: %v", err)
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !condition(); {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ps formats local time from TZ, as Go's time.Local does.
func TestDarwinStartTimeFollowsTheTimeZone(t *testing.T) {
	pid := os.Getpid()
	start, err := darwinStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	for _, zone := range []string{"UTC", "Asia/Kolkata", "America/St_Johns", "Pacific/Kiritimati"} {
		location, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		text := startText(start.In(location))
		want, _ := psInfo(t, pid, "LC_ALL=C", "TZ="+zone)
		if startIdentity(text) != want.StartTime {
			t.Fatalf("%s: text %q differs from ps", zone, text)
		}
	}
}

// darwinStart reads a process's start time from the kernel.
func darwinStart(pid int) (time.Time, error) {
	var kinfo unix.KinfoProc
	if _, err := sysctl([]int32{ctlKern, kernProc, kernProcPID, int32(pid)}, unsafe.Pointer(&kinfo), unix.SizeofKinfoProc); err != nil {
		return time.Time{}, err
	}
	return time.Unix(kinfo.Proc.P_starttime.Sec, 0), nil
}

func BenchmarkDarwinInfo(b *testing.B) {
	pid := os.Getpid()
	for b.Loop() {
		if _, err := New().Info(pid); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDarwinSnapshot(b *testing.B) {
	for b.Loop() {
		if _, err := New().List(); err != nil {
			b.Fatal(err)
		}
	}
}
