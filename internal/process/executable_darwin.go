package process

import (
	"bytes"
	"fmt"

	"golang.org/x/sys/unix"
)

// kern.procargs2 starts with argc, followed by the executable path and then
// argv/environment. Unlike ps comm, that first path does not use argv[0].
func darwinExecutable(pid int) (string, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", err
	}
	if len(data) <= 4 {
		return "", fmt.Errorf("missing executable for process %d", pid)
	}
	end := bytes.IndexByte(data[4:], 0)
	if end <= 0 {
		return "", fmt.Errorf("invalid executable for process %d", pid)
	}
	return string(data[4 : 4+end]), nil
}
