package model

import (
	"strings"
	"testing"
	"time"
)

func TestScheduleValidation(t *testing.T) {
	valid := Schedule{RepositoryID: "r", Cron: "0 9 * * 1-5", Template: PromptTemplateUse{Inline: "---\nagent: claude\n---\nTriage CI"}}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Schedule){
		"no repository": func(s *Schedule) { s.RepositoryID = "" },
		"no template":   func(s *Schedule) { s.Template = PromptTemplateUse{} },
		"two templates": func(s *Schedule) { s.Template.Name = "other" },
		"no cron":       func(s *Schedule) { s.Cron = "" },
		"bad cron":      func(s *Schedule) { s.Cron = "61 * * * *" },
		"seconds field": func(s *Schedule) { s.Cron = "0 0 9 * * *" },
		"@every":        func(s *Schedule) { s.Cron = "@every 1m" },
		"time zone":     func(s *Schedule) { s.Cron = "CRON_TZ=UTC 0 9 * * *" },

		"bad frontmatter": func(s *Schedule) { s.Template.Inline = "---\ninvalid: true\n---\nbody" },
	} {
		s := valid
		change(&s)
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, expression := range []string{"@daily", "*/15 * * * *", "0 9 * * MON-FRI"} {
		s := valid
		s.Cron = expression
		if err := s.Validate(); err != nil {
			t.Errorf("%s: %v", expression, err)
		}
	}
}

func TestScheduleFiresWithinGraceAndSkipsLongerMisses(t *testing.T) {
	due := time.Date(2026, 11, 19, 9, 0, 0, 0, time.Local)
	s := Schedule{Cron: "0 9 * * *", Enabled: true, NextRunAt: &due}
	if fire, _, _ := s.Due(due.Add(-time.Second)); fire {
		t.Fatal("fired early")
	}
	fire, at, next := s.Due(due.Add(4 * time.Minute))
	if !fire || !at.Equal(due) || next == nil || !next.Equal(due.AddDate(0, 0, 1).UTC()) {
		t.Fatalf("on time: fire=%v at=%v next=%v", fire, at, next)
	}
	fire, _, next = s.Due(due.Add(3 * time.Hour))
	if fire || next == nil || !next.Equal(due.AddDate(0, 0, 1).UTC()) {
		t.Fatalf("missed by hours: fire=%v next=%v", fire, next)
	}
	s.Enabled = false
	if fire, _, _ := s.Due(due); fire || s.Next(due) != nil {
		t.Fatal("disabled schedule fires")
	}
}

func TestScheduleTextRendersKnownPlaceholders(t *testing.T) {
	at := time.Date(2026, 11, 19, 9, 5, 0, 0, time.Local)
	got := RenderScheduleText("{{repo}} {{date}} {{time}} {{weekday}} {{datetime}} {{other}}", at, time.Local, "workitem")
	if got != "workitem 2026-11-19 09:05 Thursday 2026-11-19 09:05 {{other}}" {
		t.Fatal(got)
	}
}

func TestAScheduleReadsItsTimeZone(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Skip("no time zone database")
	}
	s := Schedule{RepositoryID: "r", Template: PromptTemplateUse{Inline: "---\nagent: a\n---\np"}, Cron: "0 9 * * *", TimeZone: "Europe/Paris", Enabled: true}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	// 07:30 UTC is 08:30 in Paris in winter: the next 09:00 there is 08:00 UTC.
	next := s.Next(time.Date(2026, 11, 26, 7, 30, 0, 0, time.UTC))
	if next == nil || !next.Equal(time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("next = %v", next)
	}
	if got := RenderScheduleText("{{time}}", *next, paris, "r"); got != "09:00" {
		t.Fatalf("rendered %q", got)
	}
	for _, zone := range []string{"Mars/Olympus", "Local"} {
		s.TimeZone = zone
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "time zone") {
			t.Errorf("%s: %v", zone, err)
		}
	}
}

// A one-off has a time and no cron expression, fires at that time, and has
// no next run once it passed.
func TestOneOffSchedule(t *testing.T) {
	at := time.Date(2030, 1, 2, 9, 0, 0, 0, time.UTC)
	s := Schedule{RepositoryID: "r", Template: PromptTemplateUse{Inline: "---\nagent: p\n---\nx"}, RunAt: &at, Enabled: true}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if both := (Schedule{RepositoryID: "r", Template: PromptTemplateUse{Inline: "---\nagent: p\n---\nx"}, RunAt: &at, Cron: "@daily"}); both.Validate() == nil {
		t.Fatal("a schedule with both a cron expression and a time")
	}
	if next := s.Next(at.Add(-time.Hour)); next == nil || !next.Equal(at) {
		t.Fatalf("next before its time: %v", next)
	}
	if next := s.Next(at); next != nil {
		t.Fatalf("next at its time: %v", next)
	}
	s.NextRunAt = &at
	if fire, due, _ := s.Due(at.Add(24 * time.Hour)); !fire || !due.Equal(at) {
		t.Fatal("a one-off missed by a day does not fire")
	}
}
