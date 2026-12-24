package slotagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/slotchannel"
	"github.com/regb/workitem/internal/slotlink"
	"github.com/regb/workitem/internal/testutil"
)

// network runs the relays of a slot agent, and breaks them.
type network struct {
	mu     sync.Mutex
	down   bool
	relays map[*exec.Cmd]bool
}

func (n *network) exec(ctx context.Context, args, env []string, stdin io.Reader, stdout io.Writer) error {
	n.mu.Lock()
	if n.down {
		n.mu.Unlock()
		return errors.New("no route to the slot")
	}
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{Command}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	in, err := cmd.StdinPipe()
	if err != nil {
		n.mu.Unlock()
		return err
	}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = stdout, &stderr
	if err := cmd.Start(); err != nil {
		n.mu.Unlock()
		return err
	}
	if n.relays == nil {
		n.relays = map[*exec.Cmd]bool{}
	}
	n.relays[cmd] = true
	n.mu.Unlock()
	go func() { _, _ = io.Copy(in, stdin); _ = in.Close() }()
	err = cmd.Wait()
	n.mu.Lock()
	delete(n.relays, cmd)
	n.mu.Unlock()
	if err != nil {
		return fmt.Errorf("%w: %s", err, stderr.String())
	}
	return nil
}

// kill kills every relay; with down, no other can start until up.
func (n *network) kill(down bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.down = down
	for cmd := range n.relays {
		_ = cmd.Process.Kill()
	}
}

func (n *network) up() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.down = false
}

type fixture struct {
	*Client
	network
	dir    string
	states chan string
}

func start(t *testing.T, change func(*StartOptions)) *fixture {
	t.Helper()
	f := &fixture{dir: filepath.Join(testutil.ShortTempDir(t), "r", "one"), states: make(chan string, 100)}
	options := StartOptions{Exec: f.exec, Dir: f.dir, OrphanTimeout: time.Minute, OnConnection: func(state string, _ error) { f.states <- state }}
	if change != nil {
		change(&options)
	}
	client, err := Start(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	f.Client = client
	dir := options.Dir
	t.Cleanup(func() {
		f.up()
		_ = client.Close()
		select {
		case <-client.Stopped():
		case <-time.After(20 * time.Second):
			t.Error("the link did not stop")
		}
		if pid := running(dir); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	})
	return f
}

func wait(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s", what)
		}
	}
}

// What runs in the slot, writes there and tells the host goes on over
// connections that are killed again and again, and arrives once.
func TestASessionOutlivesItsConnections(t *testing.T) {
	f := start(t, nil)
	conversation, copied := filepath.Join(t.TempDir(), "slot"), t.TempDir()
	mirror, err := f.Mirror(conversation, copied, NewBudget(1<<30))
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	socket := filepath.Join(f.dir, "events.sock")
	stop, err := f.Events(socket, func(event driverprotocol.RuntimeEvent) error {
		events = append(events, event.EventID)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	type result struct {
		code int
		err  error
	}
	ended := make(chan result, 1)
	go func() {
		code, err := f.Exec(context.Background(), ExecRequest{Argv: []string{"sh", "-c", `mkdir -p "$0"; i=0; while [ $i -lt 120 ]; do i=$((i+1)); echo "line $i" | tee -a "$0/log"; sleep 0.01; done; exit 4`, conversation}}, nil, &stdout, io.Discard)
		ended <- result{code, err}
	}()
	const count = 60
	for i := range count {
		if i%12 == 6 {
			f.kill(i%24 == 6)
			time.AfterFunc(150*time.Millisecond, f.up)
		}
		// The driver's events are taken at once, whether or not the host is
		// there.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		if err := driverprotocol.SubmitEvent(ctx, socket, driverprotocol.RuntimeEvent{EventID: strconv.Itoa(i), Type: driverprotocol.EventMessageCompleted}); err != nil {
			t.Errorf("event %d: %v", i, err)
		}
		cancel()
		time.Sleep(15 * time.Millisecond)
	}
	got := <-ended
	if got.err != nil || got.code != 4 {
		t.Fatalf("the process ended with %d, %v", got.code, got.err)
	}
	var want strings.Builder
	for i := range 120 {
		fmt.Fprintf(&want, "line %d\n", i+1)
	}
	if stdout.String() != want.String() {
		t.Errorf("output: %q", stdout.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := mirror.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(copied, "log")); string(data) != want.String() {
		t.Errorf("mirrored: %q", data)
	}
	stop()
	if len(events) != count {
		t.Errorf("%d events of %d", len(events), count)
	}
	for i, id := range events {
		if id != strconv.Itoa(i) {
			t.Fatalf("event %d is %s", i, id)
		}
	}
	if len(f.states) < 4 {
		t.Errorf("only %d changes of the connection were told", len(f.states))
	}
	// The session's end removes what the slot agent had.
	_ = f.Close()
	<-f.Stopped()
	wait(t, "removal", func() bool { _, err := os.Stat(f.dir); return os.IsNotExist(err) })
}

func TestOrphanedAgentIsStoppedAndTheHostTold(t *testing.T) {
	f := start(t, func(o *StartOptions) { o.OrphanTimeout = 300 * time.Millisecond })
	if err := f.WriteFile(context.Background(), filepath.Join(f.dir, CredentialName), []byte("secret")); err != nil {
		t.Fatal(err)
	}
	mark := t.TempDir()
	ended := make(chan error, 1)
	go func() {
		_, err := f.Exec(context.Background(), ExecRequest{Argv: []string{"sh", "-c", `trap 'echo asked > "$0/term"; exit 0' TERM; echo $$ > "$0/pid"; while :; do sleep 0.05; done`, mark}, DropOutput: true, Finally: []string{"touch", filepath.Join(mark, "finally")}}, nil, io.Discard, io.Discard)
		ended <- err
	}()
	exists := func(name string) func() bool {
		return func() bool { data, err := os.ReadFile(name); return err == nil && len(data) >= 0 }
	}
	wait(t, "process", exists(filepath.Join(mark, "pid")))
	f.kill(true)
	wait(t, "clean-up after the process", exists(filepath.Join(mark, "finally")))
	if !exists(filepath.Join(mark, "term"))() {
		t.Error("the process was not asked to end")
	}
	if _, err := os.Stat(filepath.Join(f.dir, CredentialName)); !os.IsNotExist(err) {
		t.Errorf("the credential stayed: %v", err)
	}
	select {
	case err := <-ended:
		t.Fatalf("the host heard while away: %v", err)
	default:
	}
	f.up()
	var stopped *StoppedError
	if err := <-ended; !errors.As(err, &stopped) || !strings.Contains(stopped.Reason, "out of reach for 300ms") {
		t.Fatalf("the host was told %v", err)
	}
}

func TestSlotAgentThatDiedIsReported(t *testing.T) {
	f := start(t, nil)
	_ = syscall.Kill(running(f.dir), syscall.SIGKILL)
	<-f.Done()
	var gone *slotlink.GoneError
	if !errors.As(f.Err(), &gone) || !strings.Contains(gone.Reason, "died") {
		t.Fatalf("ended with %v", f.Err())
	}
}

func TestSlotAgentEndsWithItsDirectory(t *testing.T) {
	f := start(t, nil)
	pidFile := filepath.Join(t.TempDir(), "pid")
	go func() {
		_, _ = f.Exec(context.Background(), ExecRequest{Argv: []string{"sh", "-c", `echo $$ > "$0"; exec sleep 100`, pidFile}}, nil, io.Discard, io.Discard)
	}()
	pid := 0
	wait(t, "process", func() bool {
		data, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return pid > 0
	})
	f.kill(true)
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}
	wait(t, "end of the process", func() bool { return syscall.Kill(pid, 0) != nil })
}

func TestANewSlotAgentReplacesTheOneOfADeadHost(t *testing.T) {
	old := start(t, nil)
	conversation := filepath.Join(t.TempDir(), "slot")
	if _, err := old.Exec(context.Background(), ExecRequest{Argv: []string{"sh", "-c", `mkdir "$0"; printf 'onetwo' > "$0/a"; printf new > "$0/b"; printf other > "$0/c"`, conversation}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	pid := running(old.dir)
	old.kill(true)
	next := start(t, func(o *StartOptions) {
		o.Dir, o.Replace = filepath.Join(filepath.Dir(old.dir), "two"), true
	})
	if err := syscall.Kill(pid, 0); err == nil {
		t.Error("the old slot agent still runs")
	}
	if _, err := os.Stat(old.dir); !os.IsNotExist(err) {
		t.Errorf("its directory stayed: %v", err)
	}
	// What it left is collected, and replaces nothing.
	host := t.TempDir()
	for name, data := range map[string]string{"a": "one", "c": "mine"} {
		if err := os.WriteFile(filepath.Join(host, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := next.Collect(context.Background(), conversation, host); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a": "onetwo", "b": "new", "c": "mine"} {
		if data, _ := os.ReadFile(filepath.Join(host, name)); string(data) != want {
			t.Errorf("%s: %q, want %q", name, data, want)
		}
	}
}

// A connection to a socket of the host waits while the host is away. One
// given up meanwhile never reaches it.
func TestConnectionsToTheHostWaitForIt(t *testing.T) {
	f := start(t, nil)
	socket := filepath.Join(f.dir, "api.sock")
	reached := make(chan string, 4)
	stop, err := f.Listen(socket, func(stream *slotchannel.Stream) {
		data := make([]byte, 5)
		_, _ = io.ReadFull(stream, data)
		reached <- string(data)
		_, _ = io.WriteString(stream, "done")
		_ = stream.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	f.kill(true)
	wait(t, "loss", func() bool { return !f.Attached() })
	if _, err := f.Dial(socket); !errors.Is(err, ErrDetached) {
		t.Errorf("dialling a slot out of reach: %v", err)
	}
	// The slot agent sees the relay go a moment after the host does.
	time.Sleep(100 * time.Millisecond)
	ask := func(text string) net.Conn {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, text); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	_ = ask("gone!").Close()
	kept := ask("kept!")
	defer kept.Close()
	time.Sleep(100 * time.Millisecond)
	f.up()
	answer := make([]byte, 4)
	if _, err := io.ReadFull(kept, answer); err != nil || string(answer) != "done" {
		t.Fatalf("%q, %v", answer, err)
	}
	if got := <-reached; got != "kept!" || len(reached) != 0 {
		t.Fatalf("the host was asked %q, and %d more", got, len(reached))
	}
}

func TestAFailedStartIsReported(t *testing.T) {
	n := &network{down: true}
	if _, err := Start(context.Background(), StartOptions{Exec: n.exec, Dir: "/nonexistent/r/one", OrphanTimeout: time.Minute}); err == nil || !strings.Contains(err.Error(), "no route") {
		t.Fatalf("no network: %v", err)
	}
	n.up()
	if _, err := Start(context.Background(), StartOptions{Exec: n.exec, Dir: "/dev/null/r/one", OrphanTimeout: time.Minute}); err == nil || !strings.Contains(err.Error(), "slot agent") {
		t.Fatalf("no directory: %v", err)
	}
}

func TestDroppingOutputNeverWaits(t *testing.T) {
	blocked, release := io.Pipe()
	output := newDroppingOutput()
	w := output.writer(release)
	for range 40 {
		if _, err := w.Write(bytes.Repeat([]byte("x"), 64<<10)); err != nil {
			t.Fatal(err)
		}
	}
	read := make(chan []byte)
	go func() { data, _ := io.ReadAll(blocked); read <- data }()
	wait(t, "room", func() bool { output.mu.Lock(); defer output.mu.Unlock(); return output.size == 0 })
	_, _ = io.WriteString(w, "after")
	output.close()
	_ = release.Close()
	if data := <-read; len(data) < 512<<10 || !bytes.Contains(data, []byte("bytes of output were dropped")) || !bytes.HasSuffix(data, []byte("after")) {
		t.Fatalf("%d bytes, ending %q", len(data), data[max(0, len(data)-100):])
	}
}
