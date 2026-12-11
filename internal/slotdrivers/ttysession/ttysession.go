// Package ttysession lets a slot driver's process own the terminal it was
// given, so that the terminal's size changes reach it.
//
// A TUI agent's runtime host gives its driver its own controlling terminal
// (a pane of the user's tmux): the driver's process stays in the host's
// session and receives SIGWINCH with it. The daemon gives a terminal of its
// own (a pseudo-terminal an API client drives) that is no process's
// controlling terminal: the process must start a session on it, or it never
// hears of a resize.
package ttysession

import (
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Attr returns the process attributes that make stdin the process's
// controlling terminal in a new session, when stdin is a terminal and not
// this process's own; nil otherwise.
func Attr(stdin io.Reader) *syscall.SysProcAttr {
	file, ok := stdin.(*os.File)
	if !ok || !isTerminal(file) || ownTerminal(file) {
		return nil
	}
	// Ctty is a descriptor of the child: its stdin.
	return &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
}

// ownTerminal reports a terminal that is this process's controlling
// terminal: only of that one does the kernel tell the foreground group.
// (/dev/tty is a device of its own, not the terminal it stands for.)
func ownTerminal(file *os.File) bool {
	_, err := unix.IoctlGetInt(int(file.Fd()), unix.TIOCGPGRP)
	return err == nil
}

func isTerminal(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0 && info.Mode()&os.ModeDevice != 0 && isatty(file)
}
