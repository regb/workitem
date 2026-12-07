package nofollow

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func setup(t *testing.T) (anchor, secret string) {
	t.Helper()
	root := t.TempDir()
	anchor = filepath.Join(root, "item", "sessions", "claude")
	if err := os.MkdirAll(anchor, 0o700); err != nil {
		t.Fatal(err)
	}
	secret = filepath.Join(root, "secret.json")
	if err := os.WriteFile(secret, []byte(`{"token":"SECRET"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return anchor, secret
}

func TestOpenReadsARegularFile(t *testing.T) {
	anchor, _ := setup(t)
	path := filepath.Join(anchor, "sub", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadFile(anchor, path, 0)
	if err != nil || string(data) != "line\n" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	if _, err := ReadFile(anchor, path, 2); err == nil {
		t.Fatal("read past its limit")
	}
	entries, err := ReadDir(anchor, filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
}

func TestOpenThroughALinkAboveTheAnchor(t *testing.T) {
	anchor, _ := setup(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(filepath.Dir(anchor), alias); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(alias, "claude", "session.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Stat(filepath.Join(alias, "claude"), path); err != nil {
		t.Fatalf("a link above the anchor is the host's own: %v", err)
	}
}

func TestOpenRefusesWhatASlotCanPlant(t *testing.T) {
	anchor, secret := setup(t)
	path := filepath.Join(anchor, "session.jsonl")
	if err := os.Symlink(secret, path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(anchor, path, 0); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a linked file was read: %v", err)
	}
	// Appending, the way a runtime log is opened, must not follow it either.
	if _, err := OpenFile(anchor, path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a linked log was opened: %v", err)
	}
	if data, _ := os.ReadFile(secret); string(data) != `{"token":"SECRET"}` {
		t.Fatalf("secret changed: %q", data)
	}

	// The anchor itself replaced by a link.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(anchor); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(secret), anchor); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(anchor, filepath.Join(anchor, "secret.json"), 0); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a linked anchor was followed: %v", err)
	}
	if _, err := ReadDir(anchor, anchor); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a linked anchor was listed: %v", err)
	}
	if err := os.Remove(anchor); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(anchor, 0o700); err != nil {
		t.Fatal(err)
	}

	// A directory below the anchor replaced by a link.
	if err := os.Symlink(filepath.Dir(secret), filepath.Join(anchor, "sub")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(anchor, filepath.Join(anchor, "sub", "secret.json"), 0); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a linked directory was followed: %v", err)
	}

	// A hard link to a host file.
	hard := filepath.Join(anchor, "hard.jsonl")
	if err := os.Link(secret, hard); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(anchor, hard, os.O_WRONLY|os.O_TRUNC, 0); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a hard link was opened: %v", err)
	}
	if data, _ := os.ReadFile(secret); string(data) != `{"token":"SECRET"}` {
		t.Fatalf("a refused hard link was truncated: %q", data)
	}

	// A FIFO must not block the reader.
	fifo := filepath.Join(anchor, "fifo.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(anchor, fifo); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a FIFO was opened: %v", err)
	}
	// Names outside the anchor are refused.
	if _, err := Open(anchor, secret); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a path outside the anchor was opened: %v", err)
	}
}

func TestOpenKeepsAbsenceRecognizable(t *testing.T) {
	anchor, _ := setup(t)
	for _, path := range []string{filepath.Join(anchor, "missing.jsonl"), filepath.Join(anchor, "missing", "x.jsonl")} {
		if _, err := Open(anchor, path); !os.IsNotExist(err) {
			t.Fatalf("%s: %v", path, err)
		}
	}
	file, err := OpenFile(anchor, filepath.Join(anchor, "new.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, "x"); err != nil {
		t.Fatal(err)
	}
	file.Close()
}

// A sandbox that grants a process one file refuses reading the directories
// above it: the file is opened as named, still refused when it is a link.
func TestOpenLogInsideADeniedDirectory(t *testing.T) {
	top := t.TempDir()
	runtimes := filepath.Join(top, "runtimes")
	anchor := filepath.Join(runtimes, "tui-1")
	if err := os.MkdirAll(anchor, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(top, "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(anchor, "link.log")); err != nil {
		t.Fatal(err)
	}
	// Searchable, not readable: paths through it resolve, opening it fails.
	if err := os.Chmod(runtimes, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(runtimes, 0o700) })
	if _, err := os.Open(runtimes); err == nil {
		t.Skip("running as a user who reads any directory")
	}

	log, err := OpenLog(filepath.Join(anchor, "runtime.log"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.WriteString("line\n"); err != nil {
		t.Fatal(err)
	}
	log.Close()
	if _, err := OpenLog(filepath.Join(anchor, "link.log")); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a link in a denied directory: %v", err)
	}
	if err := os.Link(secret, filepath.Join(anchor, "hard.log")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLog(filepath.Join(anchor, "hard.log")); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("a hard link in a denied directory: %v", err)
	}
	// Deeper than the anchor, the walk is still required.
	if _, err := OpenFile(runtimes, filepath.Join(anchor, "runtime.log"), os.O_RDONLY, 0); err == nil {
		t.Fatal("opened below an anchor whose parent cannot be read")
	}
}
