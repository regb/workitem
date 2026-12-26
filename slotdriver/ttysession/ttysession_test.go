package ttysession

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/creack/pty"
)

func TestAttr(t *testing.T) {
	if Attr(strings.NewReader("")) != nil {
		t.Fatal("a reader got a session")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if Attr(r) != nil {
		t.Fatal("a pipe got a session")
	}
	master, tty, err := pty.Open()
	if err != nil {
		t.Skip("no pseudo-terminal:", err)
	}
	defer master.Close()
	defer tty.Close()
	// A test process has no controlling terminal of this pseudo-terminal.
	if attr := Attr(tty); attr == nil || !attr.Setsid || !attr.Setctty || attr.Ctty != 0 {
		t.Fatalf("a terminal of its own: %+v", attr)
	}
}

// ownTerminalVariable has the test binary report, as a child, whether its
// own controlling terminal would get a session.
const ownTerminalVariable = "TTYSESSION_TEST_OWN_TERMINAL"

func TestMain(m *testing.M) {
	if os.Getenv(ownTerminalVariable) != "" {
		if Attr(os.Stdin) != nil {
			os.Exit(3)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// A process's own controlling terminal, such as a tmux pane, stays its
// session's: a new session on it would fail.
func TestAttrLeavesTheCallersOwnTerminal(t *testing.T) {
	master, tty, err := pty.Open()
	if err != nil {
		t.Skip("no pseudo-terminal:", err)
	}
	defer master.Close()
	defer tty.Close()
	child := exec.Command(os.Args[0], "-test.run=^$")
	child.Env = append(os.Environ(), ownTerminalVariable+"=1")
	child.Stdin, child.Stdout, child.Stderr = tty, tty, tty
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := child.Run(); err != nil {
		t.Fatalf("its own terminal got a session: %v", err)
	}
}
