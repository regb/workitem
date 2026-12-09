package daemonapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// scheduleTick is how often the daemon looks for due schedules. Firings run
// up to a tick late, well within model.ScheduleGrace.
const scheduleTick = 30 * time.Second

func scheduleMessage(value model.Schedule) *v1.Schedule {
	out := &v1.Schedule{Id: value.ID, Revision: value.Revision, RepositoryId: value.RepositoryID, Cron: value.Cron, TimeZone: value.TimeZone, Template: scheduleTemplateMessage(value.Template), Enabled: value.Enabled, CreatedAt: timestamppb.New(value.CreatedAt), UpdatedAt: timestamppb.New(value.UpdatedAt), LastItemId: value.LastItemID, LastError: value.LastError, MaxOpen: uint32(value.MaxOpen), LastSkip: value.LastSkip}
	if value.NextRunAt != nil {
		out.NextRunAt = timestamppb.New(*value.NextRunAt)
	}
	if value.RunAt != nil {
		out.RunAt = timestamppb.New(*value.RunAt)
	}
	if value.LastRunAt != nil {
		out.LastRunAt = timestamppb.New(*value.LastRunAt)
	}
	return out
}

func scheduleTemplateMessage(use model.PromptTemplateUse) *v1.PromptTemplateUse {
	return &v1.PromptTemplateUse{Name: use.Name, Inline: use.Inline, Variables: use.Variables}
}

func scheduleTemplateModel(use *v1.PromptTemplateUse) model.PromptTemplateUse {
	if use == nil {
		return model.PromptTemplateUse{}
	}
	return model.PromptTemplateUse{Name: use.Name, Inline: use.Inline, Variables: use.Variables}
}

func (s *Server) renderScheduleTemplate(ctx context.Context, value model.Schedule, at time.Time) (*v1.RenderedPromptTemplate, error) {
	repo, err := s.repo(ctx, value.RepositoryID)
	if err != nil {
		return nil, rpcError(err)
	}
	location, err := value.Location()
	if err != nil {
		return nil, invalid(err.Error())
	}
	rendered, err := s.renderPromptTemplate(ctx, scheduleTemplateMessage(value.Template), value.RepositoryID, model.PromptTemplateVariables(repo.Name, at.In(location)))
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(rendered.Body) == "" {
		return nil, invalid("a schedule requires a template with a nonempty body")
	}
	if rendered.AgentProfile != "" {
		profiles, err := s.Local.AgentProfiles(ctx)
		if err != nil {
			return nil, rpcError(err)
		}
		if _, ok := profiles.Find(rendered.AgentProfile); !ok {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no agent profile %s", rendered.AgentProfile))
		}
	}
	if rendered.AgentSettings, err = app.NormalizeAgentSettings(rendered.AgentSettings); err != nil {
		return nil, invalid(err.Error())
	}
	return rendered, nil
}

func scheduleError(err error) error {
	if errors.Is(err, coordinator.ErrScheduleChanged) {
		return connect.NewError(connect.CodeAborted, err)
	}
	return rpcError(err)
}

func (s *Server) ListSchedules(ctx context.Context, req *connect.Request[v1.ListSchedulesRequest]) (*connect.Response[v1.ListSchedulesResponse], error) {
	values, err := s.Core.Database().ListSchedules()
	if err != nil {
		return nil, rpcError(err)
	}
	out := &v1.ListSchedulesResponse{Schedules: []*v1.Schedule{}}
	for _, value := range values {
		if !s.mayViewRepository(ctx, value.RepositoryID) {
			continue
		}
		out.Schedules = append(out.Schedules, scheduleMessage(value))
	}
	return connect.NewResponse(out), nil
}

func (s *Server) PutSchedule(ctx context.Context, req *connect.Request[v1.PutScheduleRequest]) (*connect.Response[v1.PutScheduleResponse], error) {
	r := req.Msg.Schedule
	if r == nil {
		return nil, invalid("schedule is required")
	}
	value := model.Schedule{ID: r.Id, RepositoryID: r.RepositoryId, Cron: r.Cron, TimeZone: r.TimeZone, Template: scheduleTemplateModel(r.Template), Enabled: r.Enabled, MaxOpen: int(r.MaxOpen)}
	if r.RunAt != nil {
		if err := r.RunAt.CheckValid(); err != nil {
			return nil, invalid("invalid run_at: " + err.Error())
		}
		at := r.RunAt.AsTime().UTC()
		value.RunAt = &at
	}
	if err := value.Validate(); err != nil {
		return nil, invalid(err.Error())
	}
	if value.Enabled && value.Once() && !value.RunAt.After(time.Now()) {
		return nil, invalid("run_at is in the past: a one-off runs at a future time")
	}
	repo, err := s.repo(ctx, value.RepositoryID)
	if err != nil {
		return nil, rpcError(err)
	}
	value.RepositoryID = repo.Id
	if _, err := s.renderScheduleTemplate(ctx, value, time.Now()); err != nil {
		return nil, err
	}
	saved, err := s.Core.Database().PutSchedule(value, req.Msg.ExpectedRevision, time.Now().UTC())
	if err != nil {
		return nil, scheduleError(err)
	}
	return connect.NewResponse(&v1.PutScheduleResponse{Schedule: scheduleMessage(saved)}), nil
}

func (s *Server) DeleteSchedule(ctx context.Context, req *connect.Request[v1.DeleteScheduleRequest]) (*connect.Response[v1.DeleteScheduleResponse], error) {
	if err := s.Core.Database().DeleteSchedule(req.Msg.Id); err != nil {
		return nil, scheduleError(err)
	}
	return connect.NewResponse(&v1.DeleteScheduleResponse{}), nil
}

func (s *Server) RunSchedule(ctx context.Context, req *connect.Request[v1.RunScheduleRequest]) (*connect.Response[v1.RunScheduleResponse], error) {
	value, found, err := s.Core.Database().Schedule(req.Msg.Id)
	if err != nil {
		return nil, rpcError(err)
	}
	if !found {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("schedule %s not found", req.Msg.Id))
	}
	id, err := model.NewID()
	if err != nil {
		return nil, rpcError(err)
	}
	// Running a schedule by hand is a person's explicit request: max_open
	// limits only the firings the daemon makes on its own.
	itemID, err := s.fireSchedule(ctx, value, time.Now().UTC(), "schedule:"+value.ID+":run:"+id, false)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.RunScheduleResponse{ItemId: itemID}), nil
}

// scheduleClient is the client the daemon runs schedules as: a run is the
// schedule's, not the caller's, and the scheduler has no caller at all.
const scheduleClient = "wi-schedule"

// fireSchedule starts the schedule's item as the dashboard starts one: the
// prompt as its description and first message, a generated title unless the
// schedule sets one, and a headless agent. key makes a repeated firing
// create no second item. The outcome is recorded on the schedule: at once
// when the item cannot be created, and when its start finishes, so a run
// whose prompt never reached the agent says why.
func (s *Server) fireSchedule(ctx context.Context, value model.Schedule, at time.Time, key string, capped bool) (string, error) {
	open, closed := s.openScheduleRuns(ctx, value)
	if capped && value.MaxOpen > 0 && len(open) >= value.MaxOpen {
		reason := fmt.Sprintf("skipped: %d of its runs still open (%s), and max_open is %d", len(open), strings.Join(open, ", "), value.MaxOpen)
		if err := s.Core.Database().RecordScheduleSkip(value.ID, at, reason, closed); err != nil {
			fmt.Fprintf(os.Stderr, "wi: record schedule %s skip: %v\n", value.ID, err)
		}
		return "", nil
	}
	if err := s.Core.Database().ForgetScheduleRuns(value.ID, closed); err != nil {
		fmt.Fprintf(os.Stderr, "wi: forget closed schedule %s runs: %v\n", value.ID, err)
	}
	// A schedule's run is its owner's standing instruction, delivered later.
	ctx, done := s.actOnItself(ctx, "", scheduleClient, "schedule", model.Origin{Actor: model.OperatorUser, Cause: "schedule:" + value.ID})
	rendered, err := s.renderScheduleTemplate(ctx, value, at)
	if err != nil {
		done(nil)
		if recordErr := s.Core.Database().RecordScheduleRun(value.ID, at, "", err.Error()); recordErr != nil {
			fmt.Fprintf(os.Stderr, "wi: record schedule %s render failure: %v\n", value.ID, recordErr)
		}
		return "", err
	}
	request := &v1.CreateAndStartItemRequest{
		Item:  &v1.CreateItemRequest{RepositoryId: value.RepositoryID, Title: rendered.Title, GenerateTitle: rendered.Title == "", Description: rendered.Body, Labels: rendered.Labels, AgentProfile: rendered.AgentProfile, AgentSettings: rendered.AgentSettings, PlacementProfile: rendered.Placement, RequestId: key},
		Start: &v1.StartOptions{Prompt: rendered.Body, Mode: v1.AgentMode_AGENT_MODE_HEADLESS, ClientMessageId: key},
	}
	itemID, failure := "", ""
	created, err := s.CreateAndStartItem(ctx, connect.NewRequest(request))
	var job *v1.Job
	if created != nil && created.Msg.Item != nil {
		itemID, job = created.Msg.Item.Id, created.Msg.Job
	}
	done(job)
	if err != nil {
		failure = err.Error()
		if itemID == "" {
			itemID = partialItem(err)
		}
	}
	if recordErr := s.Core.Database().RecordScheduleRun(value.ID, at, itemID, failure); recordErr != nil {
		fmt.Fprintf(os.Stderr, "wi: record schedule %s run: %v\n", value.ID, recordErr)
	}
	if job != nil && err == nil && s.startCallback() {
		go func() {
			defer s.callbacks.Done()
			if outcome := s.jobOutcome(s.ctx, job.Id); outcome != nil && outcome.State != v1.JobState_JOB_STATE_SUCCEEDED {
				failure := outcome.Error
				if failure == "" {
					failure = "the run's start did not finish"
				}
				if recordErr := s.Core.Database().RecordScheduleOutcome(value.ID, itemID, "starting the run: "+failure); recordErr != nil {
					fmt.Fprintf(os.Stderr, "wi: record schedule %s outcome: %v\n", value.ID, recordErr)
				}
			}
		}()
	}
	return itemID, err
}

// openScheduleRuns sorts the runs a schedule remembers into those still open
// (backlog or active) and those closed or gone. Its latest run counts too,
// for runs started before schedules remembered them.
func (s *Server) openScheduleRuns(ctx context.Context, value model.Schedule) (open, closed []string) {
	runs := append([]string(nil), value.OpenRuns...)
	if value.LastItemID != "" && !slices.Contains(runs, value.LastItemID) {
		runs = append(runs, value.LastItemID)
	}
	for _, id := range runs {
		item, err := s.canonical(ctx, id, 0)
		if err != nil || item.Manifest.State == model.StateClosed {
			closed = append(closed, id)
			continue
		}
		open = append(open, id)
	}
	return open, closed
}

// runDueSchedules fires every enabled schedule due at now. Each firing is
// taken once: the schedule moves to its next run before the item is
// created, so a crash in between skips that run rather than repeating it.
func (s *Server) runDueSchedules(now time.Time) {
	values, err := s.Core.Database().ListSchedules()
	if err != nil {
		fmt.Fprintf(os.Stderr, "wi: list schedules: %v\n", err)
		return
	}
	for _, value := range values {
		if value.NextRunAt == nil || now.Before(*value.NextRunAt) {
			continue
		}
		fire, due, _ := value.Due(now)
		if _, taken, err := s.Core.Database().AdvanceSchedule(value.ID, due, now); err != nil || !taken {
			if err != nil {
				fmt.Fprintf(os.Stderr, "wi: advance schedule %s: %v\n", value.ID, err)
			}
			continue
		}
		if !fire {
			continue
		}
		if !s.startCallback() {
			return
		}
		go func(value model.Schedule, due time.Time) {
			defer s.callbacks.Done()
			ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
			defer cancel()
			_, _ = s.fireSchedule(ctx, value, due, "schedule:"+value.ID+":"+strconv.FormatInt(due.Unix(), 10), true)
		}(value, due)
	}
}

// startCallback registers background work, unless the server is closing.
func (s *Server) startCallback() bool {
	s.callbackMu.Lock()
	defer s.callbackMu.Unlock()
	if s.callbacksClosed {
		return false
	}
	s.callbacks.Add(1)
	return true
}

func (s *Server) scheduleLoop() {
	defer s.callbacks.Done()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-timer.C:
			s.runDueSchedules(time.Now().UTC())
			timer.Reset(scheduleTick)
		}
	}
}

// partialItem is the item a partial outcome names, if any.
func partialItem(err error) string {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		return ""
	}
	for _, detail := range ce.Details() {
		value, e := detail.Value()
		if outcome, ok := value.(*v1.PartialOutcome); e == nil && ok {
			return outcome.ItemId
		}
	}
	return ""
}
