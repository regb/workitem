package posixslot

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/regb/workitem/internal/testutil"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

func TestMain(m *testing.M) { os.Exit(testutil.RunIsolatedTests(m.Run)) }

// bareClient is an exec through a client that, like kubectl exec, takes an
// argv and streams, and has no option for variables or a directory. The
// "slot" is a directory of this host. It returns the argvs it was given.
func bareClient(t *testing.T, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (Exec, func() string) {
	t.Helper()
	records := filepath.Join(t.TempDir(), "exec")
	if err := os.Mkdir(records, 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []string
	run := func(argv []string) *exec.Cmd {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, strings.Join(argv, " "))
		return exec.Command(argv[0], argv[1:]...)
	}
	return Exec{
			Request: request, Stdio: stdio, Records: records, Dir: filepath.Dir(records),
			Client: func(_ context.Context, argv []string) (*exec.Cmd, func(), error) {
				return run(argv), func() {}, nil
			},
			Script: func(_ context.Context, stdin io.Reader, script string, args ...string) (string, error) {
				cmd := run(append([]string{"/bin/sh", "-c", script, "sh"}, args...))
				cmd.Stdin = stdin
				out, err := cmd.Output()
				return string(out), err
			},
			Failure:     func(int, string) error { return nil },
			ClientGrace: time.Second,
		}, func() string {
			mu.Lock()
			defer mu.Unlock()
			return strings.Join(seen, "\n")
		}
}

func scripts(t *testing.T, x Exec) []string {
	t.Helper()
	found, err := filepath.Glob(x.Records + "/*.sh")
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestSentAhead(t *testing.T) {
	hostile := "hush'\"\nhush\\"
	request := slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `printf '%s|' "$VALUE"; cat; exit 7`}, Env: map[string]string{"VALUE": hostile}}
	var out bytes.Buffer
	x, seen := bareClient(t, request, slotprotocol.Stdio{Stdin: strings.NewReader("in\nput"), Stdout: &out})
	code, err := x.Run(t.Context())
	if err != nil || code != 7 || out.String() != hostile+"|in\nput" {
		t.Fatalf("%d, %v, %q", code, err, out.String())
	}
	if strings.Contains(seen(), "hush") {
		t.Fatalf("a value is on a command line: %s", seen())
	}
}

func TestSentAheadWithATerminal(t *testing.T) {
	master, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer tty.Close()
	_ = pty.Setsize(tty, &pty.Winsize{Rows: 33, Cols: 101})
	result := filepath.Join(t.TempDir(), "result")
	request := slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `
trap 'stty size > "$1.new"; mv "$1.new" "$1"; exit 3' WINCH
stty size > "$1.first"; mv "$1.first" "$1.ready"
i=0; while [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done`, "sh", result}, Env: map[string]string{"VALUE": "hush-hush"}, TTY: true}
	x, seen := bareClient(t, request, slotprotocol.Stdio{Stdin: tty, Stdout: tty, Stderr: tty})
	go func() { _, _ = io.Copy(io.Discard, master) }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			if _, err := os.Stat(result + ".ready"); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		_ = pty.Setsize(tty, &pty.Winsize{Rows: 44, Cols: 102})
	}()
	code, err := x.Run(t.Context())
	<-done
	first, _ := os.ReadFile(result + ".ready")
	resized, _ := os.ReadFile(result)
	if err != nil || code != 3 || strings.TrimSpace(string(first)) != "33 101" || strings.TrimSpace(string(resized)) != "44 102" {
		t.Fatalf("%d, %v, sizes %q then %q", code, err, first, resized)
	}
	if strings.Contains(seen(), "hush") {
		t.Fatalf("a value is on a command line: %s", seen())
	}
	if left := scripts(t, x); len(left) != 0 {
		t.Fatalf("the script stays in the slot: %v", left)
	}
}

// A cancelled exec's process is stopped, though killing its client would
// not, and one cancelled before its process started never starts.
func TestCancel(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	request := slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `echo $$ > "$1"; exec sleep 60`, "sh", ran}}
	x, _ := bareClient(t, request, slotprotocol.Stdio{})
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for i := 0; i < 500; i++ {
			if data, _ := os.ReadFile(ran); len(data) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := x.Run(ctx); err != context.Canceled {
		t.Fatalf("cancelled: %v", err)
	}
	pid, _ := os.ReadFile(ran)
	if exec.Command("/bin/kill", "-0", strings.TrimSpace(string(pid))).Run() == nil {
		t.Fatalf("process %s outlived its cancelled exec", pid)
	}

	// The process starts only once the cancel has been through the slot.
	_ = os.Remove(ran)
	x, _ = bareClient(t, request, slotprotocol.Stdio{})
	client := x.Client
	x.Client = func(ctx context.Context, argv []string) (*exec.Cmd, func(), error) {
		cmd, release, err := client(ctx, append([]string{"/bin/sh", "-c", `sleep 0.7; exec "$@"`, "sh"}, argv...))
		return cmd, release, err
	}
	x.ClientGrace = 10 * time.Second
	ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := x.Run(ctx); err != context.DeadlineExceeded {
		t.Fatalf("cancelled early: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("an exec cancelled before it started ran")
	}
}
