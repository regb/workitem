package claude

import (
	"context"
	"testing"
	"time"
)

func TestUsageResetAtReadsTheNoticeInItsZone(t *testing.T) {
	zurich, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Skip("no zone data:", err)
	}
	newYork, _ := time.LoadLocation("America/New_York")
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	at := func(loc *time.Location, y int, m time.Month, d, h, min int) time.Time {
		return time.Date(y, m, d, h, min, 0, 0, loc)
	}
	for _, c := range []struct {
		name    string
		text    string
		written time.Time
		want    time.Time
	}{
		// The incident: written at 23:28 Zurich (UTC+1) in December, the
		// limit resets at 00:40 the next day, not at 23:40.
		{"winter, after midnight", "You've hit your 5-hour limit · resets 12:40am (Europe/Zurich)", at(zurich, 2026, 12, 10, 23, 28), at(zurich, 2026, 12, 11, 0, 40)},
		{"winter, written after midnight", "You've hit your 5-hour limit · resets 12:40am (Europe/Zurich)", at(zurich, 2026, 12, 11, 0, 5), at(zurich, 2026, 12, 11, 0, 40)},
		{"summer, after midnight", "You've hit your 5-hour limit · resets 12:40am (Europe/Zurich)", at(zurich, 2026, 7, 10, 23, 28), at(zurich, 2026, 7, 11, 0, 40)},
		{"summer, same day", "You've hit your 5-hour limit · resets 4pm (Europe/Zurich)", at(zurich, 2026, 7, 10, 13, 2), at(zurich, 2026, 7, 10, 16, 0)},
		{"noon", "resets 12pm (Europe/Zurich)", at(zurich, 2026, 7, 10, 9, 0), at(zurich, 2026, 7, 10, 12, 0)},
		{"other zone", "You've hit your limit · resets 7:15pm (America/New_York)", at(time.UTC, 2026, 12, 10, 22, 0), at(newYork, 2026, 12, 10, 19, 15)},
		{"other zone, next day", "You've hit your limit · resets 9am (Asia/Tokyo)", at(time.UTC, 2026, 12, 10, 1, 0), at(tokyo, 2026, 12, 11, 9, 0)},
		{"UTC", "resets 1am (UTC)", at(time.UTC, 2026, 12, 10, 22, 0), at(time.UTC, 2026, 12, 11, 1, 0)},
		{"dated", "You've hit your weekly limit · resets Oct 23 at 2am (Europe/Zurich)", at(zurich, 2026, 10, 21, 18, 0), at(zurich, 2026, 10, 23, 2, 0)},
		{"dated across the year", "You've hit your weekly limit · resets Jan 2 at 2am (Europe/Zurich)", at(zurich, 2026, 12, 30, 18, 0), at(zurich, 2027, 1, 2, 2, 0)},
		// Written across the switch to summer time: 1am is UTC+1, 4am UTC+2.
		{"across summer time", "resets 4am (Europe/Zurich)", at(zurich, 2026, 3, 29, 1, 0), at(zurich, 2026, 3, 29, 4, 0)},
	} {
		got, ok := usageResetAt(c.text, c.written)
		if !ok || !got.Equal(c.want) {
			t.Errorf("%s: reset %v %v, want %v", c.name, got.In(c.want.Location()), ok, c.want)
		}
	}
	// Without a zone, the notice is in the machine's own.
	written := time.Date(2026, 12, 10, 23, 28, 0, 0, time.Local)
	if got, ok := usageResetAt("You've hit your usage limit · resets 2am", written); !ok || !got.Equal(time.Date(2026, 12, 11, 2, 0, 0, 0, time.Local)) {
		t.Errorf("local notice: %v %v", got, ok)
	}
	for _, text := range []string{"You've hit your usage limit", "resets 13pm (Europe/Zurich)", "resets 2am (Nowhere/Land)", "resets soon"} {
		if got, ok := usageResetAt(text, written); ok {
			t.Errorf("%q read as %v", text, got)
		}
	}
}

func TestHistoryReadsTheUsageReset(t *testing.T) {
	if _, err := time.LoadLocation("Europe/Zurich"); err != nil {
		t.Skip("no zone data:", err)
	}
	reply := `{"type":"assistant","uuid":"limit","parentUuid":"u","isApiErrorMessage":true,"error":"rate_limit","timestamp":"2026-12-10T22:28:00.000Z","message":{"role":"assistant","model":"<synthetic>","stop_reason":"stop_sequence","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 12:40am (Europe/Zurich)"}]}}`
	path := historyFixture(t, `{"type":"user","uuid":"u","parentUuid":null,"message":{"content":"task"}}`, reply)
	page, err := ReadHistoryPage(context.Background(), path, "", "")
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	if got := page.Messages[1].UsageResetsAt; got != "2026-12-10T23:40:00Z" {
		t.Fatalf("usage resets at %q", got)
	}
	if page.Messages[0].UsageResetsAt != "" {
		t.Fatalf("prompt has a reset: %+v", page.Messages[0])
	}
}
