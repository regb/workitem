//go:build !darwin

package driverprotocol

import "syscall"

// socketPeerName is the path fd's peer bound, or "".
func socketPeerName(fd int) string {
	address, err := syscall.Getpeername(fd)
	if err != nil {
		return ""
	}
	unix, ok := address.(*syscall.SockaddrUnix)
	if !ok {
		return ""
	}
	return unix.Name
}
