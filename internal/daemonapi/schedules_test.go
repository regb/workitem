package daemonapi_test

import (
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// White-box: the daemon fires due schedules on its own clock, which no API
// call drives, so the test drives the server's RunDueSchedules.
func TestScheduleTemplatesResolveAtEachFiring(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repository := f.Repository(t, "test")
	putTemplate := func(content string) {
		t.Helper()
		call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "scheduled", RepositoryId: repository, Content: content}})
	}
	putTemplate("---\nagent: test\ntitle: First {{topic}}\nlabels: [nightly]\nreasoning: high\n---\nFirst {{topic}} for {{repo}}")
	schedule := call(t, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: &v1.Schedule{RepositoryId: repository, Cron: "@daily", Template: &v1.PromptTemplateUse{Name: "scheduled", Variables: map[string]string{"topic": "{{literal}}"}}, Enabled: true}}).Schedule
	if schedule.Template.Name != "scheduled" || schedule.Template.Inline != "" || schedule.Template.Variables["topic"] != "{{literal}}" {
		t.Fatalf("template use did not round-trip: %v", schedule)
	}
	// Resolve at firing, not at schedule creation, so edits take effect.
	putTemplate("---\nagent: test\ntitle: Updated {{topic}}\nlabels: [nightly]\nreasoning: high\n---\nUpdated {{topic}} for {{repo}}")
	id := call(t, f.Clients.Schedules.RunSchedule, &v1.RunScheduleRequest{Id: schedule.Id}).ItemId
	item := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: id, IncludeDescription: true})
	if item.Description != "Updated {{literal}} for test" || item.Item.Title != "Updated {{literal}}" || item.Item.AgentSettings["reasoning"] != "high" || len(item.Item.Labels) != 1 || item.Item.Labels[0] != "nightly" {
		t.Fatalf("rendered run: %v", item)
	}
	call(t, f.Clients.PromptTemplates.DeletePromptTemplate, &v1.DeletePromptTemplateRequest{Name: "scheduled", RepositoryId: repository})
	refused(t, connect.CodeNotFound, f.Clients.Schedules.RunSchedule, &v1.RunScheduleRequest{Id: schedule.Id})
	current := call(t, f.Clients.Schedules.ListSchedules, &v1.ListSchedulesRequest{}).Schedules[0]
	if current.LastError == "" || current.LastItemId != "" || current.LastRunAt == nil {
		t.Fatalf("render failure not recorded: %v", current)
	}
}

func TestScheduleTemplateVariablesUseFiringTimeAndZone(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repository := f.Repository(t, "test")
	schedule := call(t, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: &v1.Schedule{RepositoryId: repository, Cron: "0 9 * * *", TimeZone: "Asia/Tokyo", Template: &v1.PromptTemplateUse{Inline: "---\nagent: test\ntitle: Check {{date}} {{time}}\n---\n{{datetime}} {{weekday}} {{repo}}"}, Enabled: true}}).Schedule
	due := schedule.NextRunAt.AsTime()
	f.API().RunDueSchedules(due.Add(4 * time.Minute))
	var id string
	eventually(t, "rendered firing", func() bool {
		id = call(t, f.Clients.Schedules.ListSchedules, &v1.ListSchedulesRequest{}).Schedules[0].LastItemId
		return id != ""
	})
	item := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: id, IncludeDescription: true})
	location, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	local := due.In(location)
	if item.Item.Title != "Check "+local.Format("2006-01-02 15:04") || item.Description != local.Format("2006-01-02 15:04")+" "+local.Weekday().String()+" test" {
		t.Fatalf("firing time/zone not used: %v", item)
	}
}

func TestDueSchedulesFireLateAtMostAFewMinutes(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repository := f.Repository(t, "test")
	schedule := call(t, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: &v1.Schedule{RepositoryId: repository, Cron: "0 9 * * *", Template: &v1.PromptTemplateUse{Inline: "---\nagent: test\n---\nLook at CI"}, Enabled: true}}).Schedule
	current := func() *v1.Schedule {
		t.Helper()
		return call(t, f.Clients.Schedules.ListSchedules, &v1.ListSchedulesRequest{}).Schedules[0]
	}
	// A run a few minutes late fires, and moves the schedule to its next run.
	due := schedule.NextRunAt.AsTime()
	f.API().RunDueSchedules(due.Add(4 * time.Minute))
	eventually(t, "the due run", func() bool {
		s := current()
		return s.LastRunAt != nil && s.LastRunAt.AsTime().Equal(due)
	})
	fired := current()
	if fired.LastItemId == "" || !fired.NextRunAt.AsTime().Equal(due.AddDate(0, 0, 1)) {
		t.Fatalf("due firing: %v", fired)
	}
	call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: fired.LastItemId})
	// A run missed by more than five minutes is skipped.
	next := fired.NextRunAt.AsTime()
	f.API().RunDueSchedules(next.Add(10 * time.Minute))
	if s := current(); !s.LastRunAt.AsTime().Equal(due) || s.LastItemId != fired.LastItemId || !s.NextRunAt.AsTime().Equal(next.AddDate(0, 0, 1)) {
		t.Fatalf("missed firing: %v", s)
	}
}

// A one-off fires once, even late, and is then kept disabled with its run.
// Its time must be in the future, and it has no cron expression.
func TestOneOffSchedulesFireOnceEvenLate(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repository := f.Repository(t, "test")
	put := func(s *v1.Schedule) (*v1.Schedule, error) {
		r, err := f.Clients.Schedules.PutSchedule(t.Context(), connect.NewRequest(&v1.PutScheduleRequest{Schedule: s}))
		if err != nil {
			return nil, err
		}
		return r.Msg.Schedule, nil
	}
	at := time.Now().Add(time.Hour).Truncate(time.Second)
	if _, err := put(&v1.Schedule{RepositoryId: repository, Cron: "0 9 * * *", RunAt: timestamppb.New(at), Template: &v1.PromptTemplateUse{Inline: "---\nagent: test\n---\nx"}, Enabled: true}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("cron and run_at together: %v", err)
	}
	if _, err := put(&v1.Schedule{RepositoryId: repository, RunAt: timestamppb.New(time.Now().Add(-time.Minute)), Template: &v1.PromptTemplateUse{Inline: "---\nagent: test\n---\nx"}, Enabled: true}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("a one-off in the past: %v", err)
	}
	schedule, err := put(&v1.Schedule{RepositoryId: repository, RunAt: timestamppb.New(at), Template: &v1.PromptTemplateUse{Inline: "---\nagent: test\n---\nRemind me"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if !schedule.NextRunAt.AsTime().Equal(at) || schedule.Cron != "" {
		t.Fatalf("one-off: %v", schedule)
	}
	current := func() *v1.Schedule {
		t.Helper()
		return call(t, f.Clients.Schedules.ListSchedules, &v1.ListSchedulesRequest{}).Schedules[0]
	}
	// Missed by far longer than a cron firing's grace, it still runs.
	f.API().RunDueSchedules(at.Add(3 * time.Hour))
	eventually(t, "the one-off's run", func() bool { return current().LastItemId != "" })
	fired := current()
	if fired.Enabled || fired.NextRunAt != nil || !fired.LastRunAt.AsTime().Equal(at) {
		t.Fatalf("after its run: %v", fired)
	}
	f.API().RunDueSchedules(at.Add(4 * time.Hour))
	if again := current(); again.LastItemId != fired.LastItemId {
		t.Fatalf("a one-off ran twice: %v", again)
	}
}

// max_open keeps runs from stacking up: while as many runs as it allows are
// open, a firing starts nothing and says why. Running by hand ignores it.
// Once runs close, firings start items again.
func TestScheduleMaxOpenSkipsWhileRunsAreOpen(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repository := f.Repository(t, "test")
	refused(t, connect.CodeInvalidArgument, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: &v1.Schedule{RepositoryId: repository, Cron: "0 * * * *", Template: &v1.PromptTemplateUse{Inline: "---\nagent: test\n---\nx"}, Enabled: true, MaxOpen: 1000}})
	schedule := call(t, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: &v1.Schedule{RepositoryId: repository, Cron: "0 * * * *", Template: &v1.PromptTemplateUse{Inline: "---\nagent: test\n---\nCheck the queue"}, Enabled: true, MaxOpen: 1}}).Schedule
	if schedule.MaxOpen != 1 {
		t.Fatalf("saved: %v", schedule)
	}
	current := func() *v1.Schedule {
		t.Helper()
		return call(t, f.Clients.Schedules.ListSchedules, &v1.ListSchedulesRequest{}).Schedules[0]
	}
	fire := func() time.Time {
		t.Helper()
		due := current().NextRunAt.AsTime()
		f.API().RunDueSchedules(due)
		eventually(t, "the firing", func() bool {
			s := current()
			return s.LastRunAt != nil && s.LastRunAt.AsTime().Equal(due) && (s.LastItemId != "" || s.LastSkip != "")
		})
		return due
	}
	fire()
	first := current().LastItemId
	if first == "" {
		t.Fatalf("first firing: %v", current())
	}
	fire()
	if s := current(); s.LastItemId != "" || !strings.Contains(s.LastSkip, first) || !strings.Contains(s.LastSkip, "max_open is 1") {
		t.Fatalf("a firing while the run is open: %v", s)
	}
	// By hand, it runs anyway.
	byHand := call(t, f.Clients.Schedules.RunSchedule, &v1.RunScheduleRequest{Id: schedule.Id}).ItemId
	if byHand == "" || byHand == first {
		t.Fatalf("run by hand: %q", byHand)
	}
	// With both runs closed, the next firing starts an item.
	for _, id := range []string{first, byHand} {
		closed := call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: id, Resolution: v1.Resolution_RESOLUTION_COMPLETED})
		if closed.Job != nil {
			apitest.Wait(t, f.Clients, closed.Job)
		}
	}
	fire()
	if s := current(); s.LastItemId == "" || s.LastItemId == first || s.LastItemId == byHand || s.LastSkip != "" {
		t.Fatalf("a firing once runs closed: %v", s)
	}
	// Removing the limit lets runs stack.
	edited := current()
	edited.MaxOpen = 0
	call(t, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: edited})
	fire()
	if s := current(); s.LastItemId == "" || s.LastSkip != "" {
		t.Fatalf("a firing without a limit: %v", s)
	}
}
