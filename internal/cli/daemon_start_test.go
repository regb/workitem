package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/xdg"
)

// A client says why a starting daemon takes long, and starts no other.
func TestClientReportsABusyStart(t *testing.T) {
	paths := xdg.Paths{DataRoot: t.TempDir(), DataStateRoot: t.TempDir()}
	if err := os.WriteFile(filepath.Join(paths.DataStateRoot, "daemon-starting"), []byte("the daemon is compacting\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	var stderr bytes.Buffer
	_, _, err := ensureDaemonRunning(ctx, paths, filepath.Join(paths.DataRoot, "none.sock"), false, &stderr)
	if err == nil || strings.Count(stderr.String(), "wi: the daemon is compacting\n") != 1 {
		t.Fatalf("err %v, stderr %q", err, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(paths.DataStateRoot, "daemon.log")); !os.IsNotExist(err) {
		t.Fatalf("another daemon was started: %v", err)
	}
}
