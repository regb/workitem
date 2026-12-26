// Package slotdrivertest checks that a slot driver executable honours
// slotdriver/protocol. It runs the driver as wi does: one process per
// operation, so it exercises the real command line, input and output.
package slotdrivertest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

type TestingT interface {
	Helper()
	Fatalf(format string, args ...any)
	Logf(format string, args ...any)
	Cleanup(func())
}

type Suite struct {
	// Command runs the driver; the operation is appended.
	Command []string
	Config  json.RawMessage
	// Env is the driver's environment; nil means the test's.
	Env []string
	// MountDir is an empty host directory the slot can see, for drivers that
	// declare the mount capability. Empty skips the mount checks.
	MountDir string
	// ExecEndsProcesses says that what a command leaves in the background
	// ends with it, as in a slot whose execs each have a process namespace.
	ExecEndsProcesses bool
	// Owner and SlotID name the slot the suite creates; defaults are unique.
	Owner, SlotID string
	// Timeout bounds each operation; zero means five minutes.
	Timeout time.Duration
}

// Run creates one slot, checks every operation against it and destroys it.
func Run(t TestingT, suite Suite) {
	t.Helper()
	if len(suite.Command) == 0 {
		t.Fatalf("driver command is required")
	}
	if suite.Owner == "" {
		suite.Owner = fmt.Sprintf("slotdrivertest-%d", time.Now().UnixNano())
	}
	if suite.SlotID == "" {
		suite.SlotID = fmt.Sprintf("t%d", time.Now().UnixNano())
	}
	if suite.Timeout == 0 {
		suite.Timeout = 5 * time.Minute
	}
	ctx := context.Background()

	description := suite.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationDescribe}).Description
	if description == nil {
		t.Fatalf("describe returned no description")
	}
	if err := description.Validate(); err != nil {
		t.Fatalf("the driver %v", err)
	}
	if len(description.Protocols) > 0 && !slices.Contains(description.Protocols, slotprotocol.Version) {
		t.Fatalf("the driver speaks protocols %v, this kit checks %d", description.Protocols, slotprotocol.Version)
	}
	capabilities := description.Capabilities
	suite.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationConfigValidate})
	suite.checkVersions(t, ctx)
	if _, err := suite.call(ctx, slotprotocol.Request{Operation: "no.such.operation"}); err == nil {
		t.Fatalf("an unknown operation succeeded")
	}

	create := slotprotocol.CreateRequest{SlotID: suite.SlotID, Owner: suite.Owner, Labels: map[string]string{"slotdrivertest": "yes"}}
	if capabilities.Mount && suite.MountDir != "" {
		create.Mounts = []slotprotocol.Mount{{Path: suite.MountDir}}
	}
	created := suite.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationCreate, Create: &create}).Slot
	if created == nil || len(created.Handle) == 0 {
		t.Fatalf("create returned no handle")
	}
	handle := created.Handle
	t.Cleanup(func() {
		_, _ = suite.call(context.Background(), slotprotocol.Request{Operation: slotprotocol.OperationDestroy, Handle: handle})
	})
	if !strings.HasPrefix(created.Root, "/") {
		t.Fatalf("slot root %q is not absolute", created.Root)
	}
	if created.Platform.OS == "" || created.Platform.Arch == "" {
		t.Fatalf("create did not report the platform: %+v", created.Platform)
	}
	again := suite.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationCreate, Create: &create}).Slot
	if again == nil || again.Root != created.Root || !sameSlot(suite, ctx, created.Root, created.Handle, again.Handle) {
		t.Fatalf("a repeated create did not return the same slot")
	}
	suite.expectState(t, ctx, handle, slotprotocol.StateRunning)
	if created.Labels[slotprotocol.LabelOwner] != suite.Owner || created.Labels[slotprotocol.LabelSlot] != suite.SlotID {
		t.Fatalf("create omitted owner/slot labels: %+v", created.Labels)
	}
	otherOwner := create
	otherOwner.Owner += "-other"
	if _, err := suite.call(ctx, slotprotocol.Request{Operation: slotprotocol.OperationCreate, Create: &otherOwner}); err == nil {
		t.Fatalf("create reassigned another owner's slot")
	}

	// Exec: stdin, stdout, stderr, environment, exit status, working directory.
	stdout, stderr, code, err := suite.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `printf '%s:' "$SLOTDRIVERTEST"; cat; printf oops >&2; exit 7`}, Env: map[string]string{"SLOTDRIVERTEST": "value with spaces"}}, "from stdin")
	if err != nil || code != 7 || stdout != "value with spaces:from stdin" || stderr != "oops" {
		t.Fatalf("exec = %q, %q, %d, %v", stdout, stderr, code, err)
	}
	stdout, _, code, err = suite.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"pwd"}, Dir: created.Root}, "")
	if err != nil || code != 0 || strings.TrimSpace(stdout) != created.Root {
		t.Fatalf("exec in %s printed %q (%d, %v)", created.Root, stdout, code, err)
	}
	stdout, _, code, err = suite.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `printf ok > "$1/probe" && cat "$1/probe" && rm "$1/probe"`, "sh", created.Root}}, "")
	if err != nil || code != 0 || stdout != "ok" {
		t.Fatalf("slot root is not writable: %q (%d, %v)", stdout, code, err)
	}
	// Variables meaningful to platform CLIs must reach the process, not
	// reconfigure the driver.
	stdout, _, code, err = suite.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `printf '%s|%s|%s' "$HOME" "$PATH" "$DOCKER_HOST"`}, Env: map[string]string{"HOME": "/nonexistent-home", "PATH": "/usr/bin:/bin", "DOCKER_HOST": "unix:///nonexistent.sock"}}, "")
	if err != nil || code != 0 || stdout != "/nonexistent-home|/usr/bin:/bin|unix:///nonexistent.sock" {
		t.Fatalf("exec with HOME, PATH and DOCKER_HOST = %q (%d, %v)", stdout, code, err)
	}
	// An agent's environment can exceed what one environment variable or
	// argument may hold; the request descriptor must not reach the process.
	large := map[string]string{}
	for i := 0; i < 256; i++ {
		large[fmt.Sprintf("SLOTDRIVERTEST_%03d", i)] = strings.Repeat(string(rune('a'+i%26)), 1024)
	}
	stdout, _, code, err = suite.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `printf '%s' "$SLOTDRIVERTEST_255" | wc -c; env | grep -c '^SLOTDRIVERTEST_'; if (true <&3) 2>/dev/null; then echo inherited; fi`}, Env: large}, "")
	if fields := strings.Fields(stdout); err != nil || code != 0 || len(fields) != 2 || fields[0] != "1024" || fields[1] != "256" {
		t.Fatalf("exec with a 256 KiB environment = %q (%d, %v)", stdout, code, err)
	}
	for _, status := range []int{1, 125, 126} {
		if _, _, code, err = suite.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", fmt.Sprintf("exit %d", status)}}, ""); err != nil || code != status {
			t.Fatalf("a process exiting %d was reported as %d (%v)", status, code, err)
		}
	}
	suite.checkCancel(t, ctx, handle, created.Root)
	suite.checkStopProcessGroup(t, ctx, handle, created.Root)
	if len(create.Mounts) > 0 {
		probe := filepath.Join(suite.MountDir, "from-slot")
		_, _, code, err = suite.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `printf mounted > "$1"`, "sh", probe}}, "")
		if err != nil || code != 0 {
			t.Fatalf("write to mount: %d, %v", code, err)
		}
		data, err := os.ReadFile(probe)
		if err != nil || string(data) != "mounted" {
			t.Fatalf("the host does not see the slot's write to %s: %q, %v", probe, data, err)
		}
	}

	listed := suite.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationList, Owner: suite.Owner}).Slots
	if len(listed) != 1 || listed[0].SlotID != suite.SlotID {
		t.Fatalf("list returned %+v, want only slot %s", listed, suite.SlotID)
	}
	if listed[0].Labels["slotdrivertest"] != "yes" {
		t.Fatalf("list lost the slot's labels: %+v", listed[0].Labels)
	}
	other := suite.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationList, Owner: suite.Owner + "-other"}).Slots
	if len(other) != 0 {
		t.Fatalf("list for another owner returned %+v", other)
	}

	if capabilities.Stop {
		suite.checkStop(t, ctx, handle, created.Root)
	}

	suite.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationDestroy, Handle: handle})
	suite.expectState(t, ctx, handle, slotprotocol.StateMissing)
	suite.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationDestroy, Handle: handle})
	if _, _, code, _ := suite.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"true"}}, ""); code != slotprotocol.ExitDriverFailure {
		t.Fatalf("exec in a destroyed slot exited %d, want %d", code, slotprotocol.ExitDriverFailure)
	}
}

func sameSlot(suite Suite, ctx context.Context, root string, a, b json.RawMessage) bool {
	// Handles are opaque: check that both reach the same files.
	marker := fmt.Sprintf("marker-%d", time.Now().UnixNano())
	_, _, code, err := suite.exec(ctx, a, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `printf %s "$2" > "$1/same"`, "sh", root, marker}}, "")
	if err != nil || code != 0 {
		return false
	}
	out, _, code, err := suite.exec(ctx, b, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `cat "$1/same" && rm "$1/same"`, "sh", root}}, "")
	return err == nil && code == 0 && out == marker
}

// checkCancel starts a long process, sends SIGTERM to the driver's process
// group as wi does, and checks the process in the slot ended: it stops writing to a file. Its
// process ID would say nothing in a slot whose execs each have their own.
func (s Suite) checkCancel(t TestingT, ctx context.Context, handle json.RawMessage, root string) {
	t.Helper()
	beats := root + "/cancel.beats"
	encoded, _ := json.Marshal(slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationExec, Config: s.Config, Handle: handle, Exec: &slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `while :; do echo >> "$1"; sleep 0.2; done`, "sh", beats}}})
	cmd := s.command(context.Background(), slotprotocol.OperationExec)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	wait, err := slotprotocol.StartExec(cmd, encoded)
	if err != nil {
		t.Fatalf("start exec: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- wait() }()
	started := false
	for deadline := time.Now().Add(s.Timeout); !started && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		_, _, code, err := s.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"test", "-s", beats}}, "")
		started = err == nil && code == 0
	}
	if !started {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Fatalf("the process to cancel never started")
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Fatalf("the driver did not exit within 30s of SIGTERM")
	}
	for deadline := time.Now().Add(10 * time.Second); s.beating(t, ctx, handle, beats); {
		if time.Now().After(deadline) {
			t.Fatalf("the process still runs in the slot after its exec was cancelled")
		}
	}
	_, _, _, _ = s.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"rm", "-f", beats}}, "")
}

// checkVersions sends requests of a protocol version nobody speaks yet: a
// driver describes itself all the same, which is how a newer wi learns what
// it speaks, and refuses anything else rather than misread it.
func (s Suite) checkVersions(t TestingT, ctx context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	const unknown = 1 << 20
	send := func(operation string) (string, error) {
		input, _ := json.Marshal(slotprotocol.Request{ProtocolVersion: unknown, Operation: operation, Config: s.Config})
		cmd := s.command(ctx, operation)
		var stdout bytes.Buffer
		cmd.Stdin, cmd.Stdout = bytes.NewReader(input), &stdout
		err := cmd.Run()
		return stdout.String(), err
	}
	if out, err := send(slotprotocol.OperationDescribe); err != nil {
		t.Fatalf("describe with protocol %d failed (%v): %s", unknown, err, out)
	}
	if out, err := send(slotprotocol.OperationConfigValidate); err == nil {
		t.Fatalf("a request of protocol %d succeeded: %s", unknown, out)
	}
}

// checkStopProcessGroup runs a command that leaves a background process, and
// checks the driver ended it once the command exited.
func (s Suite) checkStopProcessGroup(t TestingT, ctx context.Context, handle json.RawMessage, root string) {
	t.Helper()
	beats := root + "/background.beats"
	s.startBackground(t, ctx, handle, beats, true)
	for deadline := time.Now().Add(10 * time.Second); s.beating(t, ctx, handle, beats); {
		if time.Now().After(deadline) {
			t.Fatalf("a background process outlived its command with stop_process_group")
		}
	}
	_, _, _, _ = s.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"rm", "-f", beats}}, "")
}

// checkStop stops the slot and starts it again: a background process an exec
// had left running is gone, and the slot's files are still there. wi hands a
// warm slot to its next item on this promise.
func (s Suite) checkStop(t TestingT, ctx context.Context, handle json.RawMessage, root string) {
	t.Helper()
	beats := root + "/stop.beats"
	s.startBackground(t, ctx, handle, beats, false)
	if !s.ExecEndsProcesses && !s.beating(t, ctx, handle, beats) {
		t.Fatalf("a background process did not outlive its command")
	}
	s.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationStop, Handle: handle})
	s.expectState(t, ctx, handle, slotprotocol.StateStopped)
	if _, _, code, _ := s.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"true"}}, ""); code != slotprotocol.ExitDriverFailure {
		t.Fatalf("exec in a stopped slot exited %d, want %d", code, slotprotocol.ExitDriverFailure)
	}
	s.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationStart, Handle: handle})
	s.expectState(t, ctx, handle, slotprotocol.StateRunning)
	// Reading the beats fails when the file did not survive.
	if s.beating(t, ctx, handle, beats) {
		t.Fatalf("a background process outlived the slot's stop")
	}
	_, _, _, _ = s.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"rm", "-f", beats}}, "")
}

// startBackground runs a command that leaves a process in the background,
// which writes to the file beats several times a second. Its writes tell
// whether it runs: a slot may not let one exec see another's processes, and
// one that restarts uses process IDs again. It ends by itself after ten
// minutes or so.
func (s Suite) startBackground(t TestingT, ctx context.Context, handle json.RawMessage, beats string, stopProcessGroup bool) {
	t.Helper()
	_, stderr, code, err := s.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `echo start > "$1"
(i=0; while [ $i -lt 3000 ]; do echo beat >> "$1"; i=$((i+1)); sleep 0.2; done) >/dev/null 2>&1 </dev/null &`, "sh", beats}, StopProcessGroup: stopProcessGroup}, "")
	if err != nil || code != 0 {
		t.Fatalf("leave a background process: %d, %v, %s", code, err, stderr)
	}
}

// beating reports whether the background process still writes to beats.
func (s Suite) beating(t TestingT, ctx context.Context, handle json.RawMessage, beats string) bool {
	t.Helper()
	out, stderr, code, err := s.exec(ctx, handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `[ -s "$1" ] || exit 1; wc -c < "$1"; sleep 1; wc -c < "$1"`, "sh", beats}}, "")
	sizes := strings.Fields(out)
	if err != nil || code != 0 || len(sizes) != 2 {
		t.Fatalf("read the slot's file %s: %q (%d, %v, %s)", beats, out, code, err, stderr)
	}
	return sizes[0] != sizes[1]
}

func (s Suite) expectState(t TestingT, ctx context.Context, handle json.RawMessage, want string) {
	t.Helper()
	status := s.must(t, ctx, slotprotocol.Request{Operation: slotprotocol.OperationStatus, Handle: handle}).Status
	if status == nil || status.State != want {
		t.Fatalf("status = %+v, want %s", status, want)
	}
}

func (s Suite) command(ctx context.Context, operation string) *exec.Cmd {
	args := append(append([]string(nil), s.Command[1:]...), operation)
	cmd := exec.CommandContext(ctx, s.Command[0], args...)
	cmd.Env = s.Env
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	return cmd
}

func (s Suite) call(ctx context.Context, request slotprotocol.Request) (slotprotocol.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	request.ProtocolVersion = slotprotocol.Version
	request.Config = s.Config
	input, err := json.Marshal(request)
	if err != nil {
		return slotprotocol.Response{}, err
	}
	cmd := s.command(ctx, request.Operation)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), &stdout, &stderr
	runErr := cmd.Run()
	var response slotprotocol.Response
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
		return response, fmt.Errorf("%s: invalid response %q (stderr %q, %v)", request.Operation, stdout.String(), stderr.String(), runErr)
	}
	if response.ProtocolVersion != slotprotocol.Version {
		return response, fmt.Errorf("%s: response protocol %d", request.Operation, response.ProtocolVersion)
	}
	if response.Error != "" {
		if runErr == nil {
			return response, fmt.Errorf("%s: error %q with a successful exit", request.Operation, response.Error)
		}
		return response, fmt.Errorf("%s: %s", request.Operation, response.Error)
	}
	if runErr != nil {
		return response, fmt.Errorf("%s: exited unsuccessfully without an error: %v", request.Operation, runErr)
	}
	return response, nil
}

func (s Suite) exec(ctx context.Context, handle json.RawMessage, request slotprotocol.ExecRequest, stdin string) (string, string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	encoded, err := json.Marshal(slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationExec, Config: s.Config, Handle: handle, Exec: &request})
	if err != nil {
		return "", "", 0, err
	}
	cmd := s.command(ctx, slotprotocol.OperationExec)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &stdout, &stderr
	wait, err := slotprotocol.StartExec(cmd, encoded)
	if err == nil {
		err = wait()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	}
	return stdout.String(), stderr.String(), 0, err
}

func (s Suite) must(t TestingT, ctx context.Context, request slotprotocol.Request) slotprotocol.Response {
	t.Helper()
	response, err := s.call(ctx, request)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return response
}
