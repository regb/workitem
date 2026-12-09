package driverprotocol

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func shortTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wi-dial-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func listenAt(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	// Connections stay open until the test ends: the peer's bound name is
	// asked once connected, and a closed peer has none.
	var mu sync.Mutex
	var open []net.Conn
	t.Cleanup(func() {
		l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range open {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			open = append(open, c)
			mu.Unlock()
		}
	}()
}

func TestDialRuntimeSocketRefusesWhatASlotCanPlant(t *testing.T) {
	root := shortTemp(t)
	mine, other := filepath.Join(root, "mine"), filepath.Join(root, "other")
	for _, dir := range []string{mine, other} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	own := filepath.Join(mine, "own.sock")
	listenAt(t, own)
	foreign := filepath.Join(other, "foreign.sock")
	listenAt(t, foreign)
	ctx := context.Background()
	if conn, err := DialRuntimeSocket(ctx, own); err != nil {
		t.Fatalf("own socket: %v", err)
	} else {
		conn.Close()
	}
	link := filepath.Join(mine, "control.sock")
	if err := os.Symlink(foreign, link); err != nil {
		t.Fatal(err)
	}
	if _, err := DialRuntimeSocket(ctx, link); err == nil {
		t.Fatal("dialed through a link")
	}
	hard := filepath.Join(mine, "hard.sock")
	if err := os.Link(foreign, hard); err == nil {
		if _, err := DialRuntimeSocket(ctx, hard); err == nil {
			t.Fatal("dialed a hard link to another socket")
		}
	}
	// A socket bound elsewhere and moved in, as a link swapped in after the
	// checks would look: the peer's bound name gives it away.
	pending := filepath.Join(other, ".p")
	listenAt(t, pending)
	moved := filepath.Join(mine, "moved.sock")
	if err := os.Rename(pending, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := DialRuntimeSocket(ctx, moved); err == nil {
		t.Fatal("dialed a socket bound in another directory")
	}
	// The socket directory itself replaced by a link.
	linkedDir := filepath.Join(root, "linked")
	if err := os.Symlink(other, linkedDir); err != nil {
		t.Fatal(err)
	}
	if _, err := DialRuntimeSocket(ctx, filepath.Join(linkedDir, "foreign.sock")); err == nil {
		t.Fatal("dialed through a linked directory")
	}
}
