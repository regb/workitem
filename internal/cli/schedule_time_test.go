package cli

import (
	"testing"
	"time"
)

// A one-off's time is read from --in or --at: a time alone is the next one
// to come.
func TestScheduleRunAt(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Skip("no time zone data")
	}
	now := time.Date(2026, 11, 30, 18, 0, 0, 0, paris)
	for _, tc := range []struct {
		at, in string
		want   time.Time
	}{
		{in: "30m", want: now.Add(30 * time.Minute)},
		{in: "2d", want: now.Add(48 * time.Hour)},
		{at: "2026-12-01 09:00", want: time.Date(2026, 12, 1, 9, 0, 0, 0, paris)},
		{at: "20:00", want: time.Date(2026, 11, 30, 20, 0, 0, 0, paris)},
		{at: "09:00", want: time.Date(2026, 12, 1, 9, 0, 0, 0, paris)},
		{at: "2026-12-01T08:00:00Z", want: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)},
	} {
		got, err := scheduleRunAt(tc.at, tc.in, "Europe/Paris", now)
		if err != nil || !got.Equal(tc.want) {
			t.Errorf("at %q in %q: %v %v, want %v", tc.at, tc.in, got, err, tc.want)
		}
	}
	for _, bad := range [][2]string{{"", "soon"}, {"", "-1h"}, {"tomorrow", ""}} {
		if _, err := scheduleRunAt(bad[0], bad[1], "", now); err == nil {
			t.Errorf("accepted at %q in %q", bad[0], bad[1])
		}
	}
}
