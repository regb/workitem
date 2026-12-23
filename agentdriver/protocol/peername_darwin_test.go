package driverprotocol

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"
)

// A server that binds the longest address macOS takes, as Node with libuv
// 1.53 does whatever the path, is still recognised by the path it bound.
func TestDialRuntimeSocketBoundWithALongAddress(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "wi-dial-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	path := filepath.Join(root, "long.sock")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	address := [255]byte{255, syscall.AF_UNIX}
	copy(address[2:], path)
	if _, _, errno := syscall.RawSyscall(syscall.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&address)), uintptr(len(address))); errno != 0 {
		t.Fatal(errno)
	}
	if err := syscall.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}
	conn, err := DialRuntimeSocket(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}
