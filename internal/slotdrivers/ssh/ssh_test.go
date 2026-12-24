package ssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
	"github.com/regb/workitem/internal/testutil"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/slotdrivertest"
)

// serveVariable makes the test binary serve one operation, as wi runs a
// slot driver.
const serveVariable = "WI_TEST_SSH_SLOT_SERVE"

func TestMain(m *testing.M) {
	if os.Getenv(serveVariable) != "" {
		slotprotocol.Main(context.Background(), Driver{}, os.Args[len(os.Args)-1:])
	}
	sshtest.Prepare()
	os.Exit(testutil.RunIsolatedTests(m.Run))
}

func TestConfig(t *testing.T) {
	for config, ok := range map[string]bool{
		`{"host":"box.example"}`: true,
		`{"host":"box","port":2222,"user":"me","identity_file":"/k/id","known_hosts":"/k/hosts","root":"/srv/wi","options":["ProxyJump=gate","Compression=yes"]}`: true,
		`{"host":"::1"}`:                                            true,
		`{}`:                                                        false,
		`{"host":"-oProxyCommand=x"}`:                               false,
		`{"host":"me@box"}`:                                         false,
		`{"host":"box","user":"-x"}`:                                false,
		`{"host":"box","port":70000}`:                               false,
		`{"host":"box","port":"22"}`:                                false,
		`{"host":"box","identity_file":"id"}`:                       false,
		`{"host":"box","root":"/a/../b"}`:                           false,
		`{"host":"box","known_hosts":"/a\""}`:                       false,
		`{"host":"box","unknown":true}`:                             false,
		`{"host":"box","options":["ProxyCommand=touch /tmp/x"]}`:    false,
		`{"host":"box","options":["stricthostkeychecking=no"]}`:     false,
		`{"host":"box","options":["Compression"]}`:                  false,
		`{"host":"box","options":["Compression=yes\nForwardX11="]}`: false,
	} {
		if err := (Driver{}).ValidateConfig(context.Background(), json.RawMessage(config)); (err == nil) != ok {
			t.Errorf("%s: %v", config, err)
		}
	}
}

func TestHandle(t *testing.T) {
	for raw, ok := range map[string]bool{
		`{"dir":"/home/box/.wi-slots/wi-1"}`: true,
		`{"dir":"/"}`:                        false,
		`{"dir":"/etc"}`:                     false,
		`{"dir":"/home/box/../x"}`:           false,
		`{"dir":"slots/wi-1"}`:               false,
		`{"dir":"/home/box/Documents"}`:      false,
		`{}`:                                 false,
	} {
		if _, err := parseHandle(json.RawMessage(raw)); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// An exec's environment and arguments arrive as they are, whatever they
// hold, and the process's stdin follows untouched.
func TestExecLine(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := handle{Dir: filepath.Join(dir, "wi-1")}
	for _, name := range []string{"w", "exec"} {
		if err := os.MkdirAll(filepath.Join(h.Dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(h.Dir, "owner"), []byte("o\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hostile := "a'b\"c\nd\\n$HOME `id` \\\n end\\"
	var stdout bytes.Buffer
	x := Driver{}.exec(Config{}, h, slotprotocol.ExecRequest{
		Argv: []string{"sh", "-c", `printf '%s|%s|' "$VALUE" "$1"; pwd; cat`, "sh", hostile},
		Env:  map[string]string{"VALUE": hostile},
	}, slotprotocol.Stdio{Stdin: strings.NewReader("first\nsecond"), Stdout: &stdout})
	x.Client = func(_ context.Context, argv []string) (*exec.Cmd, func(), error) {
		// As the server runs it: a command line for the user's shell.
		return exec.Command("/bin/sh", "-c", remote(argv)), func() {}, nil
	}
	code, err := x.Run(context.Background())
	if want := hostile + "|" + hostile + "|" + h.root() + "\nfirst\nsecond"; err != nil || code != 0 || stdout.String() != want {
		t.Fatalf("got %q, %d, %v\nwant %q", stdout.String(), code, err, want)
	}
	// A stopped slot refuses, and keeps no record.
	if err := os.WriteFile(filepath.Join(h.Dir, "stopped"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var failure *connectionError
	if _, err := x.Run(context.Background()); !errors.As(err, &failure) || !strings.Contains(err.Error(), "the slot is stopped") {
		t.Fatalf("a stopped slot: %v", err)
	}
}

func TestConformance(t *testing.T) {
	t.Parallel()
	m := sshtest.Start(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	slotdrivertest.Run(t, slotdrivertest.Suite{Command: []string{executable}, Config: m.JSON(), Env: append(os.Environ(), serveVariable+"=1")})
	if left := m.Run(t, "ls -A ~/.wi-slots"); left != "" {
		t.Fatalf("the destroyed slot left %q", left)
	}
}

func newSlot(t *testing.T, d Driver, config json.RawMessage, id string) slotprotocol.Slot {
	t.Helper()
	slot, err := d.Create(context.Background(), config, slotprotocol.CreateRequest{SlotID: id, Owner: "ssh-test"})
	if err != nil {
		t.Fatal(err)
	}
	return slot
}

func run(t *testing.T, d Driver, config json.RawMessage, slot slotprotocol.Slot, script string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code, err := d.Exec(context.Background(), config, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", script}}, slotprotocol.Stdio{Stdout: &stdout, Stderr: &stderr})
	if err != nil || code != 0 {
		t.Fatalf("%s: %d, %v, %s", script, code, err, stderr.String())
	}
	return stdout.String()
}

func TestSlots(t *testing.T) {
	m := sshtest.Start(t)
	config := m.JSON()
	ctx := context.Background()
	d := Driver{}
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[user]\n\tname = Slot Test\n\temail = slot-test@example.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	slot := newSlot(t, d, config, "one")
	other := newSlot(t, d, config, "one-more")

	if got := run(t, d, config, slot, "git config user.name; git config user.email"); got != "Slot Test\nslot-test@example.invalid\n" {
		t.Errorf("git identity: %q", got)
	}

	// Stopping a slot ends what it left running, and nothing of the others.
	run(t, d, config, slot, `trap '' TERM; (trap '' TERM; exec `+m.Setsid()+`sleep 611) >/dev/null 2>&1 </dev/null &`)
	run(t, d, config, other, m.Setsid()+`sleep 612 >/dev/null 2>&1 </dev/null &`)
	awaitProcesses(t, m, "sleep 61", 2)
	if err := d.Stop(ctx, config, slot.Handle); err != nil {
		t.Fatal(err)
	}
	if got := m.Processes(t, "sleep 61"); got != "sleep 612" {
		t.Errorf("after the stop: %q", got)
	}
	if status, err := d.Status(ctx, config, slot.Handle); err != nil || status.State != slotprotocol.StateStopped {
		t.Errorf("stopped slot: %+v, %v", status, err)
	}
	// Creating it again starts it, with its files.
	if again := newSlot(t, d, config, "one"); string(again.Handle) != string(slot.Handle) {
		t.Errorf("created %s again as %s", slot.Handle, again.Handle)
	}
	run(t, d, config, slot, "true")

	// More at once than a connection's sessions (10 by default).
	var wg sync.WaitGroup
	failures := make(chan error, 25)
	for i := range 25 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var stdout bytes.Buffer
			code, err := d.Exec(ctx, config, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", "cat; sleep 1"}}, slotprotocol.Stdio{Stdin: strings.NewReader(fmt.Sprint(i)), Stdout: &stdout, Stderr: io.Discard})
			if err != nil || code != 0 || stdout.String() != fmt.Sprint(i) {
				failures <- fmt.Errorf("exec %d: %q, %d, %v", i, stdout.String(), code, err)
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}

	// Read-only directories do not keep a slot from being destroyed.
	run(t, d, config, slot, `mkdir -p ro/in && touch ro/in/f && chmod 500 ro/in`)
	for _, s := range []slotprotocol.Slot{slot, other} {
		if err := d.Destroy(ctx, config, s.Handle); err != nil {
			t.Error(err)
		}
	}
	if got := m.Run(t, "ls -A ~/.wi-slots") + m.Processes(t, "sleep 61"); got != "" {
		t.Errorf("left after destroying: %q", got)
	}
}

// awaitProcesses waits until count processes of the machine hold text.
func awaitProcesses(t *testing.T, m *sshtest.Machine, text string, count int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		got := m.Processes(t, text)
		if got != "" && strings.Count(got, "\n")+1 == count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("processes with %q: %q, want %d", text, got, count)
		}
	}
}

// What a stop has to end in spite of what the process did to get away: its
// parents ended, or it left their directory, session or group. On a Mac the
// programs Apple ships tell nothing of their environment.
func TestStopFindsProcesses(t *testing.T) {
	t.Parallel()
	m := sshtest.Start(t)
	d := Driver{}
	slot := newSlot(t, d, m.JSON(), "stop")
	quiet := " >/dev/null 2>&1 </dev/null"
	// An orphan of an exec's group that left the directory, once other
	// execs dropped the records of those that ended.
	run(t, d, m.JSON(), slot, "cd /; sleep 621"+quiet+" &")
	run(t, d, m.JSON(), slot, "true")
	// An orphan of a session of its own.
	run(t, d, m.JSON(), slot, m.Setsid()+"sleep 622"+quiet+" &")
	// Descendants away from the directory, each of a session of its own,
	// whose parent ends first.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = d.Exec(ctx, m.JSON(), slot.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", "cd /; sh -c 'trap \"\" TERM; sleep 623; :'"}}, slotprotocol.Stdio{Stdout: io.Discard, Stderr: io.Discard})
	}()
	awaitProcesses(t, m, "sleep 623", 2)
	// Somebody else's, in a directory whose name starts like the slot's.
	var h handle
	if err := json.Unmarshal(slot.Handle, &h); err != nil {
		t.Fatal(err)
	}
	m.Run(t, "mkdir "+h.Dir+"-other && cd "+h.Dir+"-other && { "+m.Setsid()+"sleep 624"+quiet+" & }")
	awaitProcesses(t, m, "sleep 624", 1)
	if err := d.Stop(context.Background(), m.JSON(), slot.Handle); err != nil {
		t.Fatal(err)
	}
	if got := m.Processes(t, "sleep 62"); got != "sleep 624" {
		t.Errorf("after the stop: %q", got)
	}
	<-done
	m.Run(t, "pkill -f 'sleep 62[4]'")
}

// Nothing of a process's environment appears on a command line of the
// remote machine, nor stays in a file.
func TestEnvironmentIsPrivate(t *testing.T) {
	t.Parallel()
	m := sshtest.Start(t)
	d := Driver{}
	slot := newSlot(t, d, m.JSON(), "env")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	master, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer tty.Close()
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for _, terminal := range []bool{false, true} {
			stdio := slotprotocol.Stdio{Stdout: io.Discard, Stderr: io.Discard}
			if terminal {
				stdio = slotprotocol.Stdio{Stdin: tty, Stdout: tty, Stderr: tty}
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = d.Exec(ctx, m.JSON(), slot.Handle, slotprotocol.ExecRequest{Argv: []string{"sleep", "613"}, Env: map[string]string{"SECRET": "hush-hush"}, TTY: terminal}, stdio)
			}()
		}
		wg.Wait()
	}()
	awaitProcesses(t, m, "sleep 613", 2)
	if got := m.Processes(t, "hush-hush") + m.Run(t, "grep -r hush-hush ~/.wi-slots; true"); got != "" {
		t.Errorf("the environment is visible: %q", got)
	}
	cancel()
	<-done
	if got := m.Processes(t, "sleep 613"); got != "" {
		t.Errorf("cancelled processes still run: %q", got)
	}
}

func TestTerminal(t *testing.T) {
	t.Parallel()
	m := sshtest.Start(t)
	d := Driver{}
	slot := newSlot(t, d, m.JSON(), "tty")
	master, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer tty.Close()
	_ = pty.Setsize(tty, &pty.Winsize{Rows: 33, Cols: 101})
	var output bytes.Buffer
	copied := make(chan struct{})
	go func() { defer close(copied); _, _ = io.Copy(&output, master) }()
	code, err := d.Exec(context.Background(), m.JSON(), slot.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `stty size; printf '%s\n' "$VALUE"; exit 3`}, Env: map[string]string{"VALUE": "a b"}, TTY: true}, slotprotocol.Stdio{Stdin: tty, Stdout: tty, Stderr: tty})
	_ = tty.Close()
	select {
	case <-copied:
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal stays open")
	}
	if err != nil || code != 3 || !strings.Contains(output.String(), "33 101") || !strings.Contains(output.String(), "a b") {
		t.Fatalf("%d, %v, %q", code, err, output.String())
	}
}

// A dropped connection fails what ran over it at once, though its stdin
// stays open, and what comes next connects again.
func TestConnectionLoss(t *testing.T) {
	t.Parallel()
	m := sshtest.Start(t)
	d := Driver{}
	slot := newSlot(t, d, m.JSON(), "loss")
	stdin, hold := io.Pipe()
	defer hold.Close()
	result := make(chan error, 1)
	go func() {
		_, err := d.Exec(context.Background(), m.JSON(), slot.Handle, slotprotocol.ExecRequest{Argv: []string{"cat"}}, slotprotocol.Stdio{Stdin: stdin, Stdout: io.Discard, Stderr: io.Discard})
		result <- err
	}()
	time.Sleep(time.Second)
	m.Kill()
	select {
	case err := <-result:
		var lost *connectionError
		if !errors.As(err, &lost) {
			t.Fatalf("a dropped connection ended the exec with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the exec outlived its connection")
	}
	if got := run(t, d, m.JSON(), slot, "echo back"); got != "back\n" {
		t.Fatalf("after the loss: %q", got)
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	m := sshtest.Start(t)
	ctx := context.Background()
	d := Driver{}
	create := func(config json.RawMessage) error {
		_, err := d.Create(ctx, config, slotprotocol.CreateRequest{SlotID: "no", Owner: "ssh-test"})
		return err
	}
	// Another machine's key.
	settings := m.Config()
	empty := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	settings["known_hosts"] = empty
	unknown, _ := json.Marshal(settings)
	if err := create(unknown); err == nil || !strings.Contains(err.Error(), "Host key verification failed") {
		t.Errorf("an unknown host: %v", err)
	}
	// A root too long for sockets.
	settings = m.Config()
	settings["root"] = m.Home + "/" + strings.Repeat("long", 20)
	long, _ := json.Marshal(settings)
	if err := create(long); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("a long root: %v", err)
	}
	// A shell that prints when it starts.
	m.Run(t, `printf 'command="echo welcome; eval \\"$SSH_ORIGINAL_COMMAND\\"" ' > ~/new && cat ~/.ssh/authorized_keys >> ~/new && cat ~/new > ~/.ssh/authorized_keys`)
	noisy := Driver{unshared: true}
	if _, err := noisy.Create(ctx, m.JSON(), slotprotocol.CreateRequest{SlotID: "no", Owner: "ssh-test"}); err == nil || !strings.Contains(err.Error(), "prints output") {
		t.Errorf("a noisy shell: %v", err)
	}
}
