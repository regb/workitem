package daemonapi_test

import (
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// White-box: the daemon fires due schedules on its own clock, which no API
// call drives, so the test drives the server's RunDueSchedules.
func TestDueSchedulesFireLateAtMostAFewMinutes(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repository := f.Repository(t, "test")
	schedule := call(t, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: &v1.Schedule{RepositoryId: repository, Cron: "0 9 * * *", Prompt: "Look at CI", AgentProfile: "test", Enabled: true}}).Schedule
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
	if _, err := put(&v1.Schedule{RepositoryId: repository, Cron: "0 9 * * *", RunAt: timestamppb.New(at), Prompt: "x", AgentProfile: "test", Enabled: true}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("cron and run_at together: %v", err)
	}
	if _, err := put(&v1.Schedule{RepositoryId: repository, RunAt: timestamppb.New(time.Now().Add(-time.Minute)), Prompt: "x", AgentProfile: "test", Enabled: true}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("a one-off in the past: %v", err)
	}
	schedule, err := put(&v1.Schedule{RepositoryId: repository, RunAt: timestamppb.New(at), Prompt: "Remind me", AgentProfile: "test", Enabled: true})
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
