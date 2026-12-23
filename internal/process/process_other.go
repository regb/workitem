//go:build !darwin

package process

import "fmt"

func darwinExecutable(pid int) (string, error) {
	return "", fmt.Errorf("Darwin process inspection unavailable for process %d", pid)
}

func darwinEnvironmentVariable(pid int, _ string) (string, error) {
	return "", fmt.Errorf("Darwin process inspection unavailable for process %d", pid)
}

func darwinProcess(pid int) (map[int]Info, error) {
	return nil, fmt.Errorf("Darwin process inspection unavailable for process %d", pid)
}

func darwinSnapshot() (map[int]Info, error) {
	return nil, fmt.Errorf("Darwin process inspection unavailable")
}

func darwinCommandLine(info Info) Info { return info }
