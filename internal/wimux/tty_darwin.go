//go:build darwin

package wimux

import (
	"golang.org/x/sys/unix"
	"os"
)

func terminalFile(file *os.File) bool {
	_, err := unix.IoctlGetTermios(int(file.Fd()), unix.TIOCGETA)
	return err == nil
}
