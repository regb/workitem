package process

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestParseStatHandlesCommandWithSpaces(t *testing.T) {
	info, err := parseStat(123, "123 (pi worker) S 45 123 1 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 999")
	if err != nil {
		t.Fatal(err)
	}
	if info.PID != 123 || info.PPID != 45 || info.PGRP != 123 || info.StartTime != 999 || info.Command != "pi worker" || info.State != "S" {
		t.Fatalf("info = %+v", info)
	}
}

func TestFindDescendantUsesTargetedChildrenTraversal(t *testing.T) {
	root := t.TempDir()
	writeProcess := func(pid, ppid int, command, children string) {
		dir := filepath.Join(root, fmt.Sprint(pid))
		if err := os.MkdirAll(filepath.Join(dir, "task", fmt.Sprint(pid)), 0o700); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) S %d %d 1 0 -1 0 0 0 0 0 0 0 0 0 0 0 0 0 999", pid, command, ppid, pid)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(command+"\x00"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "task", fmt.Sprint(pid), "children"), []byte(children), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeProcess(100, 1, "shell", "101")
	writeProcess(101, 100, "node", "102")
	writeProcess(102, 101, "pi", "")
	writeProcess(999, 1, "pi", "") // unrelated and must not be selected
	found, ok, err := (Inspector{ProcRoot: root}).FindDescendant(100, []string{"pi"})
	if err != nil || !ok || found.PID != 102 {
		t.Fatalf("found=%+v ok=%v err=%v", found, ok, err)
	}
}

func TestMatchesCommandLine(t *testing.T) {
	info := Info{PID: 1, Command: "node", Cmdline: []string{"node", "/x/@earendil-works/pi-coding-agent/dist/index.js"}}
	if !matches(info, []string{"pi-coding-agent"}) {
		t.Fatal("expected command line match")
	}
	python := Info{PID: 2, Command: "python", Cmdline: []string{"python", "script.py"}}
	if matches(python, []string{"pi"}) {
		t.Fatal("did not expect short substring match")
	}
}

// A runtime's identity is its start time as ps reports it; reading one
// process and reading the whole table must agree on it.
func TestSingleProcessAndSnapshotAgreeOnIdentity(t *testing.T) {
	inspector := New()
	single, err := inspector.Info(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := inspector.Snapshot().Info(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if single.StartTime == 0 || single.StartTime != snapshot.StartTime || single.PGRP != snapshot.PGRP || single.PPID != snapshot.PPID {
		t.Fatalf("single=%+v snapshot=%+v", single, snapshot)
	}
	if _, err := inspector.Info(1 << 22); err == nil {
		t.Fatal("a missing process was found")
	}
}

func TestEnvironmentVariable(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestEnvironmentVariableHelper$")
	cmd.Env = append(os.Environ(), "WI_TEST_ENVIRONMENT_HELPER=a=b c")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	if _, err := stdout.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"WI_TEST_ENVIRONMENT_HELPER": "a=b c", "WI_TEST_ENVIRONMENT": ""} {
		if got, err := New().EnvironmentVariable(cmd.Process.Pid, name); err != nil || got != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
	if _, err := New().EnvironmentVariable(1<<22, "HOME"); !errors.Is(err, ErrEnvironmentHidden) {
		t.Errorf("a missing process: %v", err)
	}
}

func TestEnvironmentVariableHelper(t *testing.T) {
	if os.Getenv("WI_TEST_ENVIRONMENT_HELPER") == "" {
		t.Skip("helper")
	}
	fmt.Print("x")
	_, _ = io.Copy(io.Discard, os.Stdin)
}
