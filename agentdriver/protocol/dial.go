package driverprotocol

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// DialRuntimeSocket connects to a runtime's Unix socket. Runtime sockets
// live in a directory a process in an enclosing slot may write, where it
// could replace a socket with a link to any socket its host can reach:
// another runtime's, the daemon's own. The socket must be a socket, not a
// link, owned by this user, in a directory that is not a link; and once
// connected, its peer must have bound it in that same directory, which no
// link swapped in after the check can fake.
func DialRuntimeSocket(ctx context.Context, path string) (net.Conn, error) {
	path = filepath.Clean(path)
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, fmt.Errorf("runtime socket directory %s is not a directory", dir)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Type() != os.ModeSocket {
		return nil, fmt.Errorf("runtime socket %s is not a socket", path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && (st.Uid != uint32(os.Geteuid()) || st.Nlink != 1) {
		return nil, fmt.Errorf("runtime socket %s is not this user's own", path)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	bound := ""
	if addr, ok := conn.RemoteAddr().(*net.UnixAddr); ok && addr != nil {
		bound = addr.Name
	}
	if bound == "" || filepath.Dir(filepath.Clean(bound)) != dir {
		conn.Close()
		return nil, fmt.Errorf("runtime socket %s leads to a socket bound elsewhere (%q)", path, bound)
	}
	return conn, nil
}
