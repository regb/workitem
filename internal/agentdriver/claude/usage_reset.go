package claude

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// usageResetPattern reads the reset Claude Code names in a usage limit
// notice: "resets 2am", "resets 12:40am (Europe/Zurich)", or with a date,
// "resets Oct 23 at 2am (Europe/Zurich)". The time is a wall clock time in
// the named zone, or in the machine's own when the notice names none.
var usageResetPattern = regexp.MustCompile(`(?i)\bresets\s+(?:(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})(?:,?\s+(\d{4}))?(?:,?\s+at)?\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)\b(?:\s*\(([A-Za-z0-9_+\-/]{1,64})\))?`)

var usageResetMonths = map[string]time.Month{"jan": time.January, "feb": time.February, "mar": time.March, "apr": time.April, "may": time.May, "jun": time.June, "jul": time.July, "aug": time.August, "sep": time.September, "oct": time.October, "nov": time.November, "dec": time.December}

// usageResetAt is when the usage limit a notice reports resets, read from
// its text and the time the notice was written. A notice without a date
// resets at the next occurrence of its time after it was written; one with
// a date in the year that puts it closest after. False when the notice
// names no reset this can read, or a zone this machine does not know.
func usageResetAt(text string, written time.Time) (time.Time, bool) {
	match := usageResetPattern.FindStringSubmatch(text)
	if match == nil || written.IsZero() {
		return time.Time{}, false
	}
	location := time.Local
	if match[7] != "" {
		loaded, err := time.LoadLocation(match[7])
		if err != nil {
			return time.Time{}, false
		}
		location = loaded
	}
	hour, _ := strconv.Atoi(match[4])
	minute := 0
	if match[5] != "" {
		minute, _ = strconv.Atoi(match[5])
	}
	if hour < 1 || hour > 12 || minute > 59 {
		return time.Time{}, false
	}
	hour %= 12
	if strings.EqualFold(match[6], "pm") {
		hour += 12
	}
	local := written.In(location)
	if match[1] == "" {
		reset := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, location)
		if !reset.After(written) {
			reset = time.Date(local.Year(), local.Month(), local.Day()+1, hour, minute, 0, 0, location)
		}
		return reset.UTC(), true
	}
	month := usageResetMonths[strings.ToLower(match[1][:3])]
	day, _ := strconv.Atoi(match[2])
	if day < 1 || day > 31 {
		return time.Time{}, false
	}
	if match[3] != "" {
		year, _ := strconv.Atoi(match[3])
		return time.Date(year, month, day, hour, minute, 0, 0, location).UTC(), true
	}
	// Without a year, the date is the nearest one: a notice written on
	// Dec 31 that resets on Jan 1 resets next year.
	reset := time.Date(local.Year(), month, day, hour, minute, 0, 0, location)
	if reset.Before(written.AddDate(0, -6, 0)) {
		reset = time.Date(local.Year()+1, month, day, hour, minute, 0, 0, location)
	}
	return reset.UTC(), true
}
