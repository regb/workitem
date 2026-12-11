package codex

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// Failure reasons the driver reports.
const (
	reasonUsageLimit = "usage_limit"
	reasonAuthFailed = "native_auth_failed"
)

// usageProvider is the provider whose quota a usage limit reports, as the
// usage plugin names it.
const usageProvider = "codex"

// reasonUsageProvider names the provider of a usage_limit reason.
func reasonUsageProvider(reason string) string {
	if reason == reasonUsageLimit {
		return usageProvider
	}
	return ""
}

// classify reads a turn's final error: a usage limit when Codex says the
// usage or rate limit was exceeded, or its retries ended on HTTP 429; an
// authentication failure on unauthorized, HTTP 401 or 403. Codex names
// error kinds in camelCase on the wire and snake_case in rollouts; kinds
// it adds later are neither.
func classify(info json.RawMessage, message string) string {
	kind, status := errorKind(info)
	switch normalizeKind(kind) {
	case "usagelimitexceeded", "ratelimitexceeded":
		return reasonUsageLimit
	case "unauthorized":
		return reasonAuthFailed
	case "contextwindowexceeded", "sessionbudgetexceeded":
		return ""
	}
	switch status {
	case 429:
		return reasonUsageLimit
	case 401, 403:
		return reasonAuthFailed
	}
	lower := strings.ToLower(message)
	if strings.Contains(lower, "invalid_api_key") || strings.Contains(lower, "auth error code") {
		return reasonAuthFailed
	}
	return ""
}

func normalizeKind(kind string) string {
	return strings.ToLower(strings.ReplaceAll(kind, "_", ""))
}

// errorKind reads a CodexErrorInfo: a bare kind, or an object of one kind
// holding an HTTP status code.
func errorKind(raw json.RawMessage) (string, int) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", 0
	}
	var kind string
	if json.Unmarshal(raw, &kind) == nil {
		return kind, 0
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return "", 0
	}
	for key, value := range object {
		var detail struct {
			HTTPStatusCode  *int `json:"httpStatusCode"`
			HTTPStatusCode2 *int `json:"http_status_code"`
		}
		_ = json.Unmarshal(value, &detail)
		status := 0
		if detail.HTTPStatusCode != nil {
			status = *detail.HTTPStatusCode
		} else if detail.HTTPStatusCode2 != nil {
			status = *detail.HTTPStatusCode2
		}
		return key, status
	}
	return "", 0
}

// rateLimitWindow is one quota window: how much of it is used, and when it
// resets, in epoch seconds.
type rateLimitWindow struct {
	UsedPercent float64
	ResetsAt    int64
}

// rateLimitSnapshot is the latest known state of the account's windows.
type rateLimitSnapshot struct {
	Primary, Secondary *rateLimitWindow
}

func (s *rateLimitSnapshot) merge(other rateLimitSnapshot) {
	if other.Primary != nil {
		s.Primary = other.Primary
	}
	if other.Secondary != nil {
		s.Secondary = other.Secondary
	}
}

// reset is when the exhausted windows all reset: the latest reset among
// windows at 100%, or zero when none is exhausted or one does not say.
func (s rateLimitSnapshot) reset() time.Time {
	latest := int64(0)
	for _, w := range []*rateLimitWindow{s.Primary, s.Secondary} {
		if w == nil || w.UsedPercent < 100 {
			continue
		}
		if w.ResetsAt <= 0 {
			return time.Time{}
		}
		if w.ResetsAt > latest {
			latest = w.ResetsAt
		}
	}
	if latest == 0 {
		return time.Time{}
	}
	return time.Unix(latest, 0)
}

// storedRateLimits is a rate-limit snapshot as the rollout records it.
type storedRateLimits struct {
	LimitID *string `json:"limit_id"`
	Primary *struct {
		UsedPercent float64 `json:"used_percent"`
		ResetsAt    int64   `json:"resets_at"`
	} `json:"primary"`
	Secondary *struct {
		UsedPercent float64 `json:"used_percent"`
		ResetsAt    int64   `json:"resets_at"`
	} `json:"secondary"`
}

func (s storedRateLimits) snapshot() rateLimitSnapshot {
	var out rateLimitSnapshot
	if s.LimitID != nil && *s.LimitID != "" && *s.LimitID != "codex" {
		return out
	}
	if s.Primary != nil {
		out.Primary = &rateLimitWindow{UsedPercent: s.Primary.UsedPercent, ResetsAt: s.Primary.ResetsAt}
	}
	if s.Secondary != nil {
		out.Secondary = &rateLimitWindow{UsedPercent: s.Secondary.UsedPercent, ResetsAt: s.Secondary.ResetsAt}
	}
	return out
}

// wireRateLimits is a snapshot as the app-server sends it.
type wireRateLimits struct {
	LimitID   *string     `json:"limitId"`
	Primary   *wireWindow `json:"primary"`
	Secondary *wireWindow `json:"secondary"`
}

type wireWindow struct {
	UsedPercent float64 `json:"usedPercent"`
	ResetsAt    *int64  `json:"resetsAt"`
}

func (s wireRateLimits) snapshot() rateLimitSnapshot {
	var out rateLimitSnapshot
	if s.LimitID != nil && *s.LimitID != "" && *s.LimitID != "codex" {
		return out
	}
	convert := func(w *wireWindow) *rateLimitWindow {
		if w == nil {
			return nil
		}
		window := &rateLimitWindow{UsedPercent: w.UsedPercent}
		if w.ResetsAt != nil {
			window.ResetsAt = *w.ResetsAt
		}
		return window
	}
	out.Primary, out.Secondary = convert(s.Primary), convert(s.Secondary)
	return out
}

// usageReset is when a usage limit ends: from the exhausted windows of the
// latest snapshot, else from the notice's "try again at …" in local time,
// a minute late, else unknown.
func usageReset(limits rateLimitSnapshot, message string, at time.Time) time.Time {
	if reset := limits.reset(); !reset.IsZero() {
		return reset
	}
	return resetFromText(message, at)
}

var (
	tryAgainDate = regexp.MustCompile(`(?i)try again at ([A-Z][a-z]{2,8}) (\d{1,2})(?:st|nd|rd|th)?,? (\d{4}) (\d{1,2}):(\d{2}) ?([AP]M)`)
	tryAgainTime = regexp.MustCompile(`(?i)try again at (\d{1,2}):(\d{2}) ?([AP]M)`)
)

// resetFromText reads Codex's "try again at 3:37 PM" or "try again at
// Nov 11th, 2026 3:37 PM", in the local time zone, relative to at.
func resetFromText(message string, at time.Time) time.Time {
	if at.IsZero() {
		at = time.Now()
	}
	at = at.Local()
	clock := func(hour, minute, half string) (int, int, bool) {
		h, m := atoi(hour), atoi(minute)
		if h < 1 || h > 12 || m > 59 {
			return 0, 0, false
		}
		if strings.EqualFold(half, "PM") && h != 12 {
			h += 12
		} else if strings.EqualFold(half, "AM") && h == 12 {
			h = 0
		}
		return h, m, true
	}
	if m := tryAgainDate.FindStringSubmatch(message); m != nil {
		month, err := time.Parse("Jan", m[1][:3])
		h, minute, ok := clock(m[4], m[5], m[6])
		if err == nil && ok {
			return time.Date(atoi(m[3]), month.Month(), atoi(m[2]), h, minute, 0, 0, at.Location()).Add(time.Minute)
		}
	}
	if m := tryAgainTime.FindStringSubmatch(message); m != nil {
		h, minute, ok := clock(m[1], m[2], m[3])
		if !ok {
			return time.Time{}
		}
		reset := time.Date(at.Year(), at.Month(), at.Day(), h, minute, 0, 0, at.Location())
		if reset.Before(at) {
			reset = reset.AddDate(0, 0, 1)
		}
		return reset.Add(time.Minute)
	}
	return time.Time{}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}
