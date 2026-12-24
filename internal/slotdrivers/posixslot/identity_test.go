package posixslot

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Slots made at the same time for one user all get its identity, and one it
// has stays.
func TestGitIdentityTogether(t *testing.T) {
	home := t.TempDir()
	set := func(name, email string) error {
		cmd := exec.Command("/bin/sh", "-c", GitIdentityScript, "sh", name, email)
		cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("%v: %s", err, out)
		}
		return err
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = set("First", "first@example.invalid") }()
	}
	wg.Wait()
	_ = set("Second", "second@example.invalid")
	data, err := os.ReadFile(filepath.Join(home, ".gitconfig"))
	if err != nil || strings.Count(string(data), "First") != 1 || strings.Count(string(data), "first@example.invalid") != 1 || strings.Contains(string(data), "econd") {
		t.Fatalf("%v: %s", err, data)
	}
}
