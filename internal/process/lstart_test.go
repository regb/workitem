package process

import (
	"testing"
	"time"
)

// ps pads a single-digit day with a space, which splitting into words
// drops before hashing.
func TestStartTextPadsSingleDigitDays(t *testing.T) {
	text := startText(time.Date(2026, time.March, 1, 9, 5, 7, 0, time.UTC))
	if text != "Sun Mar  1 09:05:07 2026" {
		t.Fatalf("text = %q", text)
	}
	if startIdentity(text) != startIdentity("Sun Mar 1 09:05:07 2026") || startIdentity(text) == startIdentity("Sun Mar 01 09:05:07 2026") {
		t.Fatal("identity depends on padding")
	}
}

// The start time text is local time: the same instant reads differently,
// and so is a different identity, in another zone.
func TestStartTextUsesTheStartTimesZone(t *testing.T) {
	start := time.Date(2026, time.December, 31, 23, 30, 0, 0, time.UTC)
	if text := startText(start.In(time.FixedZone("IST", 5*3600+1800))); text != "Fri Jan  1 05:00:00 2027" {
		t.Fatalf("text = %q", text)
	}
}
