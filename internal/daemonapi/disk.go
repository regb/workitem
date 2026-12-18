package daemonapi

import (
	"fmt"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/diskspace"
)

// diskInterval, when set by tests, overrides diskspace.Interval.
var diskInterval time.Duration

// diskLoop checks the host filesystems periodically: the monitor logs once
// when one becomes nearly full and once when it recovers.
func (s *Server) diskLoop() {
	defer s.callbacks.Done()
	monitor := s.App.DiskSpace
	if monitor == nil {
		return
	}
	monitor.Check()
	interval := diskspace.Interval
	if diskInterval > 0 {
		interval = diskInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			monitor.Check()
		}
	}
}

// diskDiagnostics are one check per watched filesystem.
func (s *Server) diskDiagnostics() []*v1.Diagnostic {
	var out []*v1.Diagnostic
	for _, u := range s.App.DiskSpace.Check() {
		d := &v1.Diagnostic{Check: "disk " + u.Path, Ok: !u.Low(), Detail: fmt.Sprintf("%s free of %s", diskspace.Bytes(u.Free), diskspace.Bytes(u.Total))}
		if u.Low() {
			d.Detail = u.Describe() + "; claims, releases and slots (a VM's filesystem goes read-only) may fail until space is freed"
		}
		out = append(out, d)
	}
	return out
}

// diskProblems are the health problems of nearly full filesystems.
func (s *Server) diskProblems() []string {
	var out []string
	for _, u := range s.App.DiskSpace.Check() {
		if u.Low() {
			out = append(out, u.Describe())
		}
	}
	return out
}
