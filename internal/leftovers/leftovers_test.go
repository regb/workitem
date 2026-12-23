package leftovers

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/regb/workitem/internal/process"
	"github.com/regb/workitem/internal/testutil"
)

const helperVariable = "TEST_LEFTOVERS_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helperVariable) {
	case "sleep":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "stubborn":
		// Ignored, SIGTERM leaves it running.
		signal.Ignore(syscall.SIGTERM)
		_ = os.WriteFile(os.Args[1], nil, 0o600)
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(testutil.RunIsolatedTests(m.Run))
}

// helper runs this test binary, under the name given, marked for a claim. Its
// environment is visible on every system, unlike that of macOS's programs.
func helper(t *testing.T, name, kind, claim string, args ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatal(err)
	}
	return started(t, exec.Command(path, args...), helperVariable+"="+kind, Variable+"="+claim)
}

func started(t *testing.T, cmd *exec.Cmd, env ...string) *exec.Cmd {
	t.Helper()
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-done })
	return cmd
}

func alive(pid int) bool { return process.New().Alive(pid) }

func TestEndsOnlyTheClaimsProcesses(t *testing.T) {
	claim := "CLAIM-" + strconv.Itoa(os.Getpid())
	server := helper(t, "devserver", "sleep", claim)
	other := helper(t, "otherserver", "sleep", claim+"-other")
	shell := started(t, exec.Command("/bin/sh", "-c", "sleep 60; :"))
	tmux := helper(t, "tmux", "sleep", claim)
	daemon := helper(t, "wi", "sleep", claim, "daemon", "serve")
	ready := filepath.Join(t.TempDir(), "ready")
	stubborn := helper(t, "stubborn", "stubborn", claim, ready)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper did not start")
		}
	}

	warnings := End(t.Context(), claim)
	if len(warnings) != 1 || warnings[0] != "ended processes the item left running: devserver, stubborn" {
		t.Errorf("warnings = %q", warnings)
	}
	for name, cmd := range map[string]*exec.Cmd{"server": server, "stubborn": stubborn} {
		if alive(cmd.Process.Pid) {
			t.Errorf("the %s still runs", name)
		}
	}
	for name, cmd := range map[string]*exec.Cmd{"other item's server": other, "unmarked shell": shell, "tmux server": tmux, "daemon": daemon} {
		if !alive(cmd.Process.Pid) {
			t.Errorf("the %s was ended", name)
		}
	}
	if again := End(t.Context(), claim); len(again) != 0 {
		t.Errorf("nothing was left, yet: %q", again)
	}
}

// Processes whose environment is hidden are the claim's only through a
// parent or group that is, and nothing under a service is.
func TestSelection(t *testing.T) {
	type proc struct {
		parent, group int
		value, name   string // value "?" is hidden
		args          string
	}
	procs := map[int]proc{
		10: {1, 10, "", "wid", ""},                       // this process
		11: {10, 11, "C", "git", ""},                     // its child, for the item
		20: {1, 20, "C", "node", ""},                     // the claim's
		21: {20, 20, "?", "sh", ""},                      // hidden child
		22: {21, 22, "?", "sleep", ""},                   // hidden grandchild, its own group
		23: {1, 20, "?", "sleep", ""},                    // hidden orphan of its group
		24: {20, 24, "D", "node", ""},                    // child marked for another claim
		30: {1, 30, "?", "zsh", ""},                      // a person's shell
		31: {30, 31, "", "vim", ""},                      // and editor
		40: {1, 40, "C", "tmux", ""},                     // a tmux server the agent started
		41: {40, 41, "?", "zsh", ""},                     // its pane
		42: {41, 42, "C", "node", ""},                    // what runs there
		50: {1, 50, "C", "wi", "wi web"},                 // wi web
		60: {1, 60, "C", "wi", "wi list"},                // another wi command
		70: {1, 70, "C", "wi", "wi agent exec --item x"}, // another item's agent's host
		71: {70, 70, "D", "claude", ""},
	}
	x := table{processes: map[int]process.Info{}, self: 10,
		environment: func(pid int) (string, bool) { return procs[pid].value, procs[pid].value != "?" },
		command:     func(pid int) (string, []string) { return procs[pid].name, strings.Fields(procs[pid].args) },
	}
	for pid, p := range procs {
		x.processes[pid] = process.Info{PID: pid, PPID: p.parent, PGRP: p.group}
	}
	got := []int{}
	for _, info := range x.selectClaim("C") {
		got = append(got, info.PID)
	}
	if want := []int{11, 20, 21, 22, 23, 60}; !slices.Equal(got, want) {
		t.Fatalf("selected %v, want %v", got, want)
	}
}

func BenchmarkNothingLeft(b *testing.B) {
	for b.Loop() {
		End(b.Context(), "none")
	}
}
