//go:build !darwin

package process

import "fmt"

func darwinExecutable(pid int) (string, error) {
	return "", fmt.Errorf("Darwin process inspection unavailable for process %d", pid)
}
