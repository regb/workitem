package driverprotocol

import (
	"bytes"
	"syscall"
	"unsafe"
)

// socketPeerName is the path fd's peer bound, or "". macOS takes paths of up
// to 253 bytes and returns an address as long as the one bound, however short
// its path: libuv 1.53 always binds the longest. syscall.Getpeername refuses
// any longer than its own SockaddrUnix, so this reads the address itself.
func socketPeerName(fd int) string {
	// struct sockaddr_un: a length byte, a family byte and the path.
	var address [256]byte
	length := uint32(len(address))
	_, _, errno := syscall.RawSyscall(syscall.SYS_GETPEERNAME, uintptr(fd), uintptr(unsafe.Pointer(&address)), uintptr(unsafe.Pointer(&length)))
	if errno != 0 || length < 2 || address[1] != syscall.AF_UNIX {
		return ""
	}
	path := address[2:min(int(length), len(address))]
	if end := bytes.IndexByte(path, 0); end >= 0 {
		path = path[:end]
	}
	return string(path)
}
