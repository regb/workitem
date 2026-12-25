package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// recordGit restarts the daemon with a git that logs each process, one line
// of arguments each, and takes two seconds more while the file log+".slow"
// exists. It returns the real git and the log.
func (f *binaryFixture) recordGit() (git, log string) {
	f.t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		f.t.Skip("git unavailable")
	}
	bin, log := filepath.Join(f.root, "bin"), filepath.Join(f.root, "git.log")
	if err := os.MkdirAll(bin, 0700); err != nil {
		f.t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"$@\" >> '" + log + "'\n[ -e '" + log + ".slow' ] && sleep 2\nexec '" + git + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		f.t.Fatal(err)
	}
	f.run("daemon", "stop")
	for i, entry := range f.env {
		if strings.HasPrefix(entry, "PATH=") {
			f.env[i] = "PATH=" + bin + string(os.PathListSeparator) + strings.TrimPrefix(entry, "PATH=")
		}
	}
	f.run("daemon", "start")
	return git, log
}

// Reading an item runs no Git unless the caller asks how its branch compares
// with its upstream, so a slow Git delays only who asks. wi show asks, once,
// and does not inspect the checkout.
func TestReadingItemsRunsNoGit(t *testing.T) {
	f := newBinaryFixture(t)
	_, log := f.recordGit()
	f.run("repo", "add", "one", "--from", f.source)
	var created v1.CreateItemResponse
	f.json(&created, "new", "--repo", "one", "--title", "Read me")
	id := created.Item.Id
	f.run("state", "set", "active", "--item", id)
	f.run("workspace", "ensure", "--item", id)

	// commands are the Git processes started while read runs, without the
	// daemon's periodic checkout inspection, which is a lone git status.
	commands := func(read func()) (found []string) {
		t.Helper()
		if err := os.WriteFile(log, nil, 0600); err != nil {
			t.Fatal(err)
		}
		read()
		out, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line != "" && !strings.Contains(line, "status ") {
				found = append(found, line)
			}
		}
		return found
	}
	get := func(comparison bool) *v1.GetItemResponse {
		t.Helper()
		value, err := f.clients.Items.GetItem(context.Background(), connect.NewRequest(&v1.GetItemRequest{ItemId: id, IncludeComparison: comparison}))
		if err != nil {
			t.Fatal(err)
		}
		return value.Msg
	}

	var shown string
	ran := commands(func() { shown = string(f.run("show", id)) })
	comparisons := 0
	for _, line := range ran {
		if strings.Contains(line, "rev-list") {
			comparisons++
		}
		if strings.Contains(line, "--show-current") || strings.Contains(line, "rev-parse") {
			t.Errorf("wi show inspected the checkout: git %s", line)
		}
	}
	if comparisons != 1 || len(ran) > 3 {
		t.Errorf("wi show ran %d Git processes, %d comparisons:\n%s", len(ran), comparisons, strings.Join(ran, "\n"))
	}
	if !strings.Contains(shown, "Checkout: "+get(false).Item.Checkout.Claim.Path) || !strings.Contains(shown, "Ahead: 0 Behind: 0") {
		t.Errorf("wi show lacks its checkout or comparison:\n%s", shown)
	}
	if value := get(true); value.Ahead == nil || value.Behind == nil || value.ComparisonRef == "" {
		t.Errorf("comparison asked for but absent: %v", value)
	}

	if err := os.WriteFile(log+".slow", nil, 0600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if ran := commands(func() {
		if value := get(false); value.Ahead != nil || value.Behind != nil || value.ComparisonRef != "" {
			t.Errorf("comparison nobody asked for: %v", value)
		}
		f.run("list")
	}); len(ran) != 0 {
		t.Errorf("reading items ran Git:\n%s", strings.Join(ran, "\n"))
	}
	if took := time.Since(started); took > 1500*time.Millisecond {
		t.Errorf("reading items waited for a slow Git: %s", took)
	}
	if err := os.Remove(log + ".slow"); err != nil {
		t.Fatal(err)
	}
}
