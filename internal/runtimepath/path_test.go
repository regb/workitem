package runtimepath_test

import (
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/runtimepath"
	"github.com/regb/workitem/internal/testutil"
)

func TestControlAndEventSocketPathsAreBoundedAndDistinct(t *testing.T) {
	itemID, runtimeID := "01KZYHGDCECSFS4BJ2SNTQP49V", strings.Repeat("runtime-", 30)
	control, event := runtimepath.ControlSocket(itemID, runtimeID), runtimepath.EventSocket(itemID, runtimeID)
	if control == event || len(control) > 64 || len(event) > 72 || !strings.HasSuffix(control, ".sock") || !strings.HasSuffix(event, ".sock") {
		t.Fatalf("control=%q event=%q", control, event)
	}
}

func TestPortableSocketPathKeepsDataRootsIsolated(t *testing.T) {
	relative := runtimepath.ControlSocket("item-1", "runtime-1")
	candidate := filepath.Join("/private/var/folders", strings.Repeat("long-runtime-root", 8), filepath.FromSlash(relative))
	for _, goos := range []string{"darwin", "linux"} {
		first := runtimepath.PortableSocketPath(goos, candidate, "/data/root-one", relative)
		second := runtimepath.PortableSocketPath(goos, candidate, "/data/root-two", relative)
		if first == candidate || second == candidate {
			t.Fatalf("long %s path did not use fallback: first=%q second=%q", goos, first, second)
		}
		if first == second {
			t.Fatalf("different data roots share fallback path %q", first)
		}
		if again := runtimepath.PortableSocketPath(goos, candidate, "/data/root-one", relative); again != first {
			t.Fatalf("fallback path is unstable: %q != %q", again, first)
		}
		if len(first) >= 100 || len(second) >= 100 {
			t.Fatalf("fallback paths remain too long: first=%d second=%d", len(first), len(second))
		}
	}
}

// The longest path said to fit can be bound and dialed, on this system.
func TestSocketPathFits(t *testing.T) {
	dir := testutil.ShortTempDir(t)
	path := filepath.Join(dir, "s")
	for runtimepath.SocketPathFits(runtime.GOOS, path+"x") {
		path += "x"
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("a path of %d bytes: %v", len(path), err)
	}
	defer listener.Close()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("a path of %d bytes: %v", len(path), err)
	}
	conn.Close()
}
