package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Agents that share a configuration directory start at the same time: each
// one's trusted checkout stays in the file.
func TestSeedConfigTogether(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".claude.json")
	const agents = 30
	var wg sync.WaitGroup
	for i := range agents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := seedConfig(path, fmt.Sprintf("/slots/%d", i), true); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config struct{ Projects map[string]any }
	if err := json.Unmarshal(data, &config); err != nil || len(config.Projects) != agents {
		t.Fatalf("%d projects are trusted, want %d (%v)", len(config.Projects), agents, err)
	}
	if left, _ := filepath.Glob(path + ".lock"); len(left) > 0 {
		t.Fatal("the lock stays")
	}
}

// The file waits for the lock Claude holds on it, not for one a dead
// process left, and is not written when nothing changes.
func TestSeedConfigLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".claude.json")
	lock := path + ".lock"
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	seeded := make(chan error, 1)
	go func() { seeded <- seedConfig(path, "/slots/1", true) }()
	select {
	case <-seeded:
		t.Fatal("the file was changed under Claude's lock")
	case <-time.After(200 * time.Millisecond):
	}
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	if err := <-seeded; err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedConfig(path, "/slots/1", true); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the file was written again: %v", err)
	}
}
