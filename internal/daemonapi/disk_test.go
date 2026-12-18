package daemonapi

import (
	"strings"
	"testing"

	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/diskspace"
)

// wi daemon doctor and the daemon's health say when a watched filesystem
// is nearly full.
func TestDiskDiagnostics(t *testing.T) {
	const gb = 1 << 30
	free := uint64(3 * gb)
	monitor := &diskspace.Monitor{Paths: []string{"/data"}, Free: func(string) (diskspace.Usage, error) {
		return diskspace.Usage{Device: 1, Free: free, Total: 200 * gb}, nil
	}}
	s := &Server{App: &app.App{DiskSpace: monitor}}
	diagnostics := s.diskDiagnostics()
	if len(diagnostics) != 1 || diagnostics[0].Ok || diagnostics[0].Check != "disk /data" || !strings.Contains(diagnostics[0].Detail, "nearly full (3.0 GB free") {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	if problems := s.diskProblems(); len(problems) != 1 {
		t.Fatalf("problems = %q", problems)
	}
	free = 100 * gb
	if diagnostics := s.diskDiagnostics(); !diagnostics[0].Ok || diagnostics[0].Detail != "100 GB free of 200 GB" {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	if problems := s.diskProblems(); len(problems) != 0 {
		t.Fatalf("problems = %q", problems)
	}
	// Without a monitor there is nothing to report.
	s.App.DiskSpace = nil
	if len(s.diskDiagnostics()) != 0 || len(s.diskProblems()) != 0 {
		t.Fatal("reported without a monitor")
	}
}
