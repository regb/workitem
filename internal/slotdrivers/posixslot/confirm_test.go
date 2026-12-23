package posixslot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

var errLost = errors.New("connection lost")

// confirmed is bareClient for a client whose exit status says nothing, as
// it always exits with 1. Its command may be wrapped in a shell script.
func confirmed(t *testing.T, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio, wrap string) Exec {
	t.Helper()
	if wrap == "" {
		wrap = `"$@"; echo "command terminated" >&2; exit 1`
	}
	x, _ := bareClient(t, request, stdio)
	client := x.Client
	x.Confirmed = true
	x.Failure = func(int, string) error { return errLost }
	x.Client = func(ctx context.Context, argv []string) (*exec.Cmd, func(), error) {
		return client(ctx, append([]string{"/bin/sh", "-c", wrap, "sh"}, argv...))
	}
	return x
}

func TestConfirmationSplitAnywhere(t *testing.T) {
	said := "before wi-exit-nonc wi-exit-"
	all := said + "wi-exit-nonce:42\nadded by the client"
	for size := 1; size <= len(all); size++ {
		var out bytes.Buffer
		c := NewConfirmation("nonce", &out)
		for rest := all; rest != ""; {
			n := min(size, len(rest))
			_, _ = c.Write([]byte(rest[:n]))
			rest = rest[n:]
		}
		if status, ok := c.Status(); !ok || status != 42 || out.String() != said {
			t.Fatalf("by %d: %d, %v, %q", size, status, ok, out.String())
		}
	}
	for _, partial := range []string{"wi-exit-non", "wi-exit-nonce:4", ""} {
		c := NewConfirmation("nonce", nil)
		_, _ = c.Write([]byte(partial))
		if status, ok := c.Status(); ok {
			t.Errorf("%q confirmed %d", partial, status)
		}
	}
}

func TestConfirmedStatus(t *testing.T) {
	for script, want := range map[string]int{"exit 0": 0, "exit 1": 1, "exit 7": 7, "exit 255": 255, "kill -KILL $$": 137} {
		var out, stderr bytes.Buffer
		x := confirmed(t, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", "cat; echo err >&2; " + script}}, slotprotocol.Stdio{Stdin: strings.NewReader("in"), Stdout: &out, Stderr: &stderr}, "")
		code, err := x.Run(t.Context())
		if err != nil || code != want || out.String() != "in" || stderr.String() != "err\n" {
			t.Errorf("%s: %d, %v, %q, %q", script, code, err, out.String(), stderr.String())
		}
	}
	// A client that ends well without the process's status lost it.
	for _, wrap := range []string{"exit 0", "exit 1", `"$@" 2>/dev/null; exit 0`} {
		x := confirmed(t, slotprotocol.ExecRequest{Argv: []string{"true"}}, slotprotocol.Stdio{}, wrap)
		if code, err := x.Run(t.Context()); !errors.Is(err, errLost) {
			t.Errorf("%s: %d, %v", wrap, code, err)
		}
	}
}

func TestConfirmedTerminal(t *testing.T) {
	for wrap, want := range map[string]error{"": nil, "exit 0": errLost} {
		master, tty, err := pty.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer master.Close()
		defer tty.Close()
		go func() { _, _ = io.Copy(io.Discard, master) }()
		x := confirmed(t, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", "test -t 0 && exit 9"}, TTY: true}, slotprotocol.Stdio{Stdin: tty, Stdout: tty, Stderr: tty}, wrap)
		code, err := x.Run(t.Context())
		if !errors.Is(err, want) || want == nil && code != 9 {
			t.Errorf("%q: %d, %v", wrap, code, err)
		}
		if left, _ := filepath.Glob(x.Records + "/*.s*"); len(left) != 0 {
			t.Errorf("left %v", left)
		}
	}
}

// What a process leaves running is stopped with it, though it holds the
// output open and so keeps the client waiting.
func TestConfirmedStopsTheGroup(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pid")
	request := slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `sleep 60 & echo $! > "$1"; exit 4`, "sh", file}, StopProcessGroup: true}
	var out bytes.Buffer
	x := confirmed(t, request, slotprotocol.Stdio{Stdout: &out, Stderr: &out}, "")
	client := x.Client
	x.Client = func(ctx context.Context, argv []string) (*exec.Cmd, func(), error) {
		return client(ctx, append([]string{"perl", "-e", "use POSIX; if (my $p = fork) { waitpid $p, 0; exit($? >> 8) } POSIX::setsid(); exec @ARGV"}, argv...))
	}
	began := time.Now()
	code, err := x.Run(t.Context())
	if err != nil || code != 4 || time.Since(began) > 20*time.Second {
		t.Fatalf("%d, %v after %s", code, err, time.Since(began))
	}
	pid, _ := os.ReadFile(file)
	if exec.Command("/bin/kill", "-0", strings.TrimSpace(string(pid))).Run() == nil {
		t.Fatalf("process %s outlived its exec", pid)
	}
}

func TestConfirmedCancel(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pid")
	x := confirmed(t, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", `echo $$ > "$1"; exec sleep 60`, "sh", file}}, slotprotocol.Stdio{}, "")
	client := x.Client
	x.Client = func(ctx context.Context, argv []string) (*exec.Cmd, func(), error) {
		return client(ctx, append([]string{"perl", "-e", "use POSIX; if (my $p = fork) { waitpid $p, 0; exit($? >> 8) } POSIX::setsid(); exec @ARGV"}, argv...))
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for range 500 {
			if data, _ := os.ReadFile(file); len(data) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := x.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	pid, _ := os.ReadFile(file)
	if len(pid) == 0 || exec.Command("/bin/kill", "-0", strings.TrimSpace(string(pid))).Run() == nil {
		t.Fatalf("process %q outlived its cancelled exec", pid)
	}
}
