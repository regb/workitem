package slotagent

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func flushed(t *testing.T, m *Mirror) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMirrorFollowsTheSlot(t *testing.T) {
	client := connected(t)
	slotDir, hostDir := t.TempDir(), t.TempDir()
	write := func(name, content string) {
		path := filepath.Join(slotDir, name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The host already has the start of one file, and a different version
	// of another.
	os.WriteFile(filepath.Join(hostDir, "kept.jsonl"), []byte("line 1\n"), 0o600)
	os.WriteFile(filepath.Join(hostDir, "rewritten.json"), []byte(`{"old":true}`), 0o600)
	write("kept.jsonl", "line 1\nline 2\n")
	write("rewritten.json", `{"new":1234}`)
	write("sub/dir/new.jsonl", strings.Repeat("x", 3*mirrorChunk+5))
	m, err := client.Mirror(slotDir, hostDir, NewBudget(MaxMirrorTotal))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	flushed(t, m)
	for name, want := range map[string]string{"kept.jsonl": "line 1\nline 2\n", "rewritten.json": `{"new":1234}`, "sub/dir/new.jsonl": strings.Repeat("x", 3*mirrorChunk+5)} {
		if got := readFile(t, filepath.Join(hostDir, name)); got != want {
			t.Fatalf("%s: %d bytes, want %d", name, len(got), len(want))
		}
	}
	// Appends follow, a shrunk file is sent whole, and so is one rewritten
	// to the same length.
	f, _ := os.OpenFile(filepath.Join(slotDir, "kept.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("line 3\n")
	f.Close()
	write("sub/dir/new.jsonl", "short")
	write("rewritten.json", `{"neu":4321}`)
	flushed(t, m)
	for name, want := range map[string]string{"kept.jsonl": "line 1\nline 2\nline 3\n", "rewritten.json": `{"neu":4321}`, "sub/dir/new.jsonl": "short"} {
		if got := readFile(t, filepath.Join(hostDir, name)); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	// Changes arrive without a flush too.
	write("later.jsonl", "eventually")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if data, err := os.ReadFile(filepath.Join(hostDir, "later.jsonl")); err == nil && string(data) == "eventually" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a change did not arrive without a flush")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// hostileMirror starts a mirror into hostDir whose slot side writes lines.
func hostileMirror(t *testing.T, hostDir string, lines ...string) error {
	return hostileMirrorWithin(t, hostDir, NewBudget(MaxMirrorTotal), lines...)
}

func hostileMirrorWithin(t *testing.T, hostDir string, budget *Budget, lines ...string) error {
	t.Helper()
	client, slot := hostileSlot(t)
	go func() {
		stream, err := slot.Accept()
		if err != nil {
			return
		}
		reader := bufio.NewReader(stream)
		reader.ReadString('\n') // the hello
		for _, line := range lines {
			stream.Write([]byte(line))
		}
	}()
	m, err := client.Mirror("/slot/dir", hostDir, budget)
	if err != nil {
		return err
	}
	defer m.Close()
	select {
	case <-m.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the mirror accepted a hostile record")
	}
	return m.Err()
}

func record(path string, offset int64, data string, replace bool) string {
	return fmt.Sprintf(`{"path":%q,"offset":%d,"size":%d,"replace":%t}`, path, offset, len(data), replace) + "\n" + data
}

func TestMirrorRefusesHostileRecords(t *testing.T) {
	outside := t.TempDir()
	for name, test := range map[string]struct {
		lines []string
		want  string
	}{
		"parent path":          {[]string{record("../escaped", 0, "x", true)}, "plain relative"},
		"nested parent path":   {[]string{record("a/../../escaped", 0, "x", true)}, "plain relative"},
		"absolute path":        {[]string{record(filepath.Join(outside, "escaped"), 0, "x", true)}, "plain relative"},
		"backslash":            {[]string{record(`a\..\escaped`, 0, "x", true)}, "plain relative"},
		"too deep":             {[]string{record(strings.Repeat("d/", maxMirrorDepth)+"f", 0, "x", true)}, "plain relative"},
		"oversized chunk":      {[]string{fmt.Sprintf(`{"path":"f","offset":0,"size":%d}`+"\n", mirrorChunk+1)}, "bytes"},
		"negative size":        {[]string{`{"path":"f","offset":0,"size":-1}` + "\n"}, "bytes"},
		"gap in a file":        {[]string{record("f", 0, "ab", true), record("f", 5, "cd", false)}, "host has 2 bytes"},
		"replace mid-file":     {[]string{record("f", 3, "ab", true)}, "from offset"},
		"past the file bound":  {[]string{record("f", MaxMirrorFile, "x", false)}, "larger than"},
		"negative offset":      {[]string{record("f", -1, "x", false)}, "larger than"},
		"line that never ends": {[]string{strings.Repeat("x", 8192)}, "longer than"},
	} {
		t.Run(name, func(t *testing.T) {
			hostDir := t.TempDir()
			err := hostileMirror(t, hostDir, test.lines...)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ended with %v, want %q", err, test.want)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Fatalf("the mirror wrote outside its directory: %v", entries)
			}
		})
	}
}

func TestMirrorRefusesToWriteThroughHostLinks(t *testing.T) {
	outside := t.TempDir()
	for name, setup := range map[string]func(hostDir string){
		"file link":      func(hostDir string) { os.Symlink(filepath.Join(outside, "target"), filepath.Join(hostDir, "f")) },
		"directory link": func(hostDir string) { os.Symlink(outside, filepath.Join(hostDir, "d")) },
	} {
		t.Run(name, func(t *testing.T) {
			hostDir := t.TempDir()
			setup(hostDir)
			path := "f"
			if name == "directory link" {
				path = "d/f"
			}
			if err := hostileMirror(t, hostDir, record(path, 0, "x", true)); err == nil {
				t.Fatal("the mirror wrote through a link")
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Fatalf("the mirror wrote outside its directory: %v", entries)
			}
		})
	}
}

// A runtime's mirrors hold no more than their budget on the host, what the
// host held already included; a replaced file gives back what it held.
func TestMirrorStaysWithinItsBudget(t *testing.T) {
	hostDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(hostDir, "held"), []byte("123456"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := hostileMirrorWithin(t, hostDir, NewBudget(10),
		record("held", 0, "12", true),  // gives back 4 bytes: 2 held
		record("f", 0, "abcdef", true), // 8 held
		record("f", 6, "gh", false),    // 10 held
		record("f", 8, "i", false),     // refused
	)
	if err == nil || !strings.Contains(err.Error(), "more than 10 bytes") {
		t.Fatalf("ended with %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(hostDir, "f")); string(data) != "abcdefgh" {
		t.Fatalf("wrote %q", data)
	}
}
