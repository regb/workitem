package diskspace

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestLowThreshold(t *testing.T) {
	const gb = 1 << 30
	for _, tc := range []struct {
		free, total uint64
		low         bool
	}{
		{free: 3 * gb, total: 100 * gb, low: true},
		{free: 6 * gb, total: 100 * gb, low: false}, // 5% of 100 GB is 5 GB
		{free: 9 * gb, total: 1000 * gb, low: true}, // capped at 10 GB
		{free: 11 * gb, total: 1000 * gb, low: false},
		{free: 0, total: 0, low: false},
	} {
		if got := (Usage{Free: tc.free, Total: tc.total}).Low(); got != tc.low {
			t.Errorf("free %d of %d: low = %v", tc.free/gb, tc.total/gb, got)
		}
	}
}

// The monitor checks each filesystem once, logs once when one becomes low
// and once when it recovers, and says so in its note.
func TestMonitorLogsTransitionsOnce(t *testing.T) {
	const gb = 1 << 30
	free := uint64(50 * gb)
	var log bytes.Buffer
	m := &Monitor{Paths: []string{"/data", "/state", "/home", "/missing"}, Log: &log, Free: func(path string) (Usage, error) {
		switch path {
		case "/data", "/state":
			return Usage{Device: 1, Free: free, Total: 500 * gb}, nil
		case "/home":
			return Usage{Device: 2, Free: 400 * gb, Total: 500 * gb}, nil
		}
		return Usage{}, errors.New("missing")
	}}
	if got := m.Check(); len(got) != 2 || got[0].Path != "/data" || got[1].Path != "/home" {
		t.Fatalf("checked %+v", got)
	}
	if note := m.Note(); note != "" || log.Len() != 0 {
		t.Fatalf("note %q, log %q", note, log.String())
	}
	free = 3 * gb
	for range 3 {
		m.Check()
	}
	if strings.Count(log.String(), "nearly full") != 1 || !strings.Contains(log.String(), "3.0 GB free of 500 GB on the filesystem of /data") {
		t.Fatalf("log = %q", log.String())
	}
	if note := m.Note(); !strings.HasPrefix(note, "the host disk is nearly full (3.0 GB free") {
		t.Fatalf("note = %q", note)
	}
	if got := m.Check(); !got[0].Low() || got[0].Path != "/data" {
		t.Fatalf("low first: %+v", got)
	}
	free = 50 * gb
	m.Check()
	m.Check()
	if strings.Count(log.String(), "has space again") != 1 {
		t.Fatalf("log = %q", log.String())
	}
	var nilMonitor *Monitor
	if nilMonitor.Note() != "" || nilMonitor.Check() != nil {
		t.Fatal("a nil monitor reported something")
	}
}

func TestStatfsReadsARealFilesystem(t *testing.T) {
	u, err := Statfs(t.TempDir())
	if err != nil {
		t.Skip(err)
	}
	if u.Total == 0 || u.Free > u.Total {
		t.Fatalf("usage = %+v", u)
	}
}
