package daemonapi

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/proto"
)

type jobRegistry struct {
	ctx     context.Context
	mu      sync.Mutex
	entries map[string]*jobRun
	index   atomic.Pointer[jobIndex]
	wg      sync.WaitGroup
	closed  bool
	store   *coordinator.Database
	errMu   sync.Mutex
	err     error
	// itemChanged wakes change readers of an item whose job started,
	// changed phase or finished: a job starting an agent shows in its
	// status.
	itemChanged func(itemID string)
	// moved is closed, and replaced, whenever a job is created or changes
	// state or phase; Watch streams wait on it.
	movedMu sync.Mutex
	moved   chan struct{}
}

// jobIndex is published whenever registry membership changes. List reads
// neither the registry mutex nor an individual job's persistence mutex.
type jobIndex struct{ entries []*jobRun }

func (r *jobRegistry) publishLocked() {
	index := &jobIndex{entries: make([]*jobRun, 0, len(r.entries))}
	for _, job := range r.entries {
		index.entries = append(index.entries, job)
	}
	r.index.Store(index)
}

type jobRun struct {
	mu    sync.Mutex
	key   string
	value *v1.Job
	// Published values are immutable. List readers never wait for persistence.
	published  atomic.Pointer[v1.Job]
	notify     chan struct{}
	cancel     context.CancelFunc
	save       func(*v1.Job) error
	persistErr error
	// changed is told when the job's state or phase changes.
	changed func(itemID string)
	// moved is told the same, for any job.
	moved func()
}

// signal wakes Watch streams: a job was created or changed state or phase.
func (r *jobRegistry) signal() {
	r.movedMu.Lock()
	close(r.moved)
	r.moved = make(chan struct{})
	r.movedMu.Unlock()
}

// movement is closed at the next job movement.
func (r *jobRegistry) movement() <-chan struct{} {
	r.movedMu.Lock()
	defer r.movedMu.Unlock()
	return r.moved
}

func newJobRegistry(ctx context.Context) *jobRegistry {
	return &jobRegistry{ctx: ctx, entries: map[string]*jobRun{}, moved: make(chan struct{})}
}
func newPersistentJobRegistry(ctx context.Context, db *coordinator.Database) (*jobRegistry, error) {
	r := newJobRegistry(ctx)
	r.store = db
	records, err := db.APIJobs()
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		job := new(v1.Job)
		if err := proto.Unmarshal(record, job); err != nil {
			return nil, err
		}
		if job.Id == "" {
			return nil, errors.New("persisted job has no ID")
		}
		if !terminalJob(job.State) {
			job.State = v1.JobState_JOB_STATE_FAILED
			job.Error = "interrupted by a daemon restart"
			job.FinishedAt = stamp(time.Now())
			if err := r.persist(job); err != nil {
				return nil, err
			}
		}
		run := &jobRun{value: job, notify: make(chan struct{}), cancel: func() {}, save: r.persist}
		run.published.Store(job)
		r.entries[job.Id] = run
	}
	r.publishLocked()
	r.pruneLocked()
	return r, nil
}
func (r *jobRegistry) persist(value *v1.Job) error {
	if r.store == nil {
		return nil
	}
	data, err := proto.Marshal(value)
	if err == nil {
		var finished time.Time
		if terminalJob(value.State) {
			finished = value.FinishedAt.AsTime()
		}
		err = r.store.SaveAPIJob(value.Id, data, finished)
	}
	if err != nil {
		r.errMu.Lock()
		r.err = err
		r.errMu.Unlock()
	}
	return err
}
func (r *jobRegistry) healthError() error { r.errMu.Lock(); defer r.errMu.Unlock(); return r.err }
func (r *jobRegistry) pruneLocked() {
	type entry struct {
		id string
		at time.Time
	}
	var finished []entry
	for id, j := range r.entries {
		value := j.published.Load()
		if terminalJob(value.State) {
			finished = append(finished, entry{id, value.FinishedAt.AsTime()})
		}
	}
	sort.Slice(finished, func(i, j int) bool {
		if finished[i].at.Equal(finished[j].at) {
			return finished[i].id > finished[j].id
		}
		return finished[i].at.After(finished[j].at)
	})
	for i := coordinator.APIJobHistoryLimit; i < len(finished); i++ {
		delete(r.entries, finished[i].id)
	}
	if len(finished) > coordinator.APIJobHistoryLimit {
		r.publishLocked()
	}
}
func terminalJob(state v1.JobState) bool {
	return state == v1.JobState_JOB_STATE_SUCCEEDED || state == v1.JobState_JOB_STATE_FAILED || state == v1.JobState_JOB_STATE_CANCELLED
}
func (j *jobRun) snapshot() (*v1.Job, <-chan struct{}) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return proto.Clone(j.value).(*v1.Job), j.notify
}
func (j *jobRun) change(apply func(*v1.Job)) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.persistErr != nil {
		return false
	}
	next := proto.Clone(j.value).(*v1.Job)
	apply(next)
	if proto.Equal(next, j.value) {
		return true
	}
	if j.save != nil {
		if err := j.save(next); err != nil {
			j.persistErr = err
			j.cancel()
			next.State = v1.JobState_JOB_STATE_FAILED
			next.Error = "persist job summary: " + err.Error()
			next.FinishedAt = stamp(time.Now())
		}
	}
	moved := next.State != j.value.State || next.Phase != j.value.Phase
	j.value = next
	j.published.Store(next)
	close(j.notify)
	j.notify = make(chan struct{})
	if moved && j.changed != nil && next.ItemId != "" {
		j.changed(next.ItemId)
	}
	if moved && j.moved != nil {
		j.moved()
	}
	return j.persistErr == nil
}
func (r *jobRegistry) start(kind, item, repo string, run func(context.Context, *jobRun) error) *v1.Job {
	return r.startKey(kind, kind, item, repo, run)
}
func (r *jobRegistry) startKey(kind, key, item, repo string, run func(context.Context, *jobRun) error) *v1.Job {
	return r.startTargetKey(kind, key, item, repo, "", run)
}

func (r *jobRegistry) startTargetKey(kind, key, item, repo, profile string, run func(context.Context, *jobRun) error) *v1.Job {
	r.mu.Lock()
	if r.closed || r.ctx.Err() != nil {
		value := &v1.Job{Id: id(), Kind: kind, ItemId: item, RepositoryId: repo, State: v1.JobState_JOB_STATE_CANCELLED, Error: "daemon is stopping", CreatedAt: stamp(time.Now()), FinishedAt: stamp(time.Now())}
		_ = r.persist(value)
		job := &jobRun{value: value, notify: make(chan struct{}), cancel: func() {}, save: r.persist}
		job.published.Store(value)
		r.entries[value.Id] = job
		r.publishLocked()
		r.mu.Unlock()
		return proto.Clone(value).(*v1.Job)
	}
	r.pruneLocked()
	for _, entry := range r.entries {
		value := entry.published.Load()
		if entry.key == key && value.Kind == kind && value.ItemId == item && value.RepositoryId == repo && !terminalJob(value.State) {
			r.mu.Unlock()
			return proto.Clone(value).(*v1.Job)
		}
	}
	ctx, cancel := context.WithCancel(r.ctx)
	job := &jobRun{key: key, value: &v1.Job{Id: id(), Kind: kind, ItemId: item, RepositoryId: repo, PlacementProfile: profile, State: v1.JobState_JOB_STATE_QUEUED, CreatedAt: stamp(time.Now())}, notify: make(chan struct{}), cancel: cancel, save: r.persist, changed: r.itemChanged, moved: r.signal}
	job.published.Store(job.value)
	if err := r.persist(job.value); err != nil {
		r.mu.Unlock()
		cancel()
		job.value.State = v1.JobState_JOB_STATE_FAILED
		job.value.Error = err.Error()
		job.value.FinishedAt = stamp(time.Now())
		return job.value
	}
	r.entries[job.value.Id] = job
	r.publishLocked()
	r.wg.Add(1)
	r.mu.Unlock()
	if r.itemChanged != nil && item != "" {
		r.itemChanged(item)
	}
	r.signal()
	go func() {
		defer r.wg.Done()
		defer cancel()
		if !job.change(func(v *v1.Job) {
			v.State = v1.JobState_JOB_STATE_RUNNING
			v.StartedAt = stamp(time.Now())
			v.Phase = kind
		}) {
			return
		}
		err := run(ctx, job)
		job.change(func(v *v1.Job) {
			v.FinishedAt = stamp(time.Now())
			if err == nil {
				v.State = v1.JobState_JOB_STATE_SUCCEEDED
				v.Phase = "finished"
			} else {
				// Only a job that succeeded has a result.
				v.Result = nil
				v.State = v1.JobState_JOB_STATE_FAILED
				v.Error = err.Error()
				if errors.Is(err, context.Canceled) {
					v.State = v1.JobState_JOB_STATE_CANCELLED
					if r.ctx.Err() != nil {
						v.State = v1.JobState_JOB_STATE_FAILED
						v.Error = "interrupted by a daemon restart"
					}
				}
				var ce *connect.Error
				if errors.As(err, &ce) {
					for _, d := range ce.Details() {
						if value, e := d.Value(); e == nil {
							if partial, ok := value.(*v1.PartialOutcome); ok {
								v.Partial = partial
							}
						}
					}
				}
			}
			if r.ctx.Err() != nil {
				v.State = v1.JobState_JOB_STATE_FAILED
				v.Error = "interrupted by a daemon restart"
			}
		})
		r.mu.Lock()
		r.pruneLocked()
		r.mu.Unlock()
	}()
	value, _ := job.snapshot()
	return value
}
func (r *jobRegistry) get(id string) (*jobRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked()
	job := r.entries[id]
	if job == nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("job not found"))
	}
	return job, nil
}
func (r *jobRegistry) wait() {
	r.mu.Lock()
	r.closed = true
	for _, job := range r.entries {
		job.cancel()
	}
	r.mu.Unlock()
	r.wg.Wait()
}
func (r *jobRegistry) list(item string, running bool) []*v1.Job {
	index := r.index.Load()
	if index == nil {
		return []*v1.Job{}
	}
	values := []*v1.Job{}
	for _, job := range index.entries {
		value := job.published.Load()
		if (item == "" || value.ItemId == item) && (!running || !terminalJob(value.State)) {
			values = append(values, value)
		}
	}
	out := make([]*v1.Job, 0, len(values))
	for _, value := range values {
		out = append(out, proto.Clone(value).(*v1.Job))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.AsTime().After(out[j].CreatedAt.AsTime()) })
	return out
}
func (s *Server) GetJob(ctx context.Context, req *connect.Request[v1.GetJobRequest]) (*connect.Response[v1.GetJobResponse], error) {
	job, err := s.jobs.get(req.Msg.JobId)
	if err != nil {
		return nil, err
	}
	value, _ := job.snapshot()
	if !s.jobVisible(ctx, value) {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("job %s not found", req.Msg.JobId))
	}
	return response(&v1.GetJobResponse{Job: value}, nil)
}
func (s *Server) ListJobs(ctx context.Context, req *connect.Request[v1.ListJobsRequest]) (*connect.Response[v1.ListJobsResponse], error) {
	jobs := s.viewableJobs(ctx, s.jobs.list(req.Msg.ItemId, req.Msg.RunningOnly))
	start, end, next, err := page(req.Msg.PageToken, req.Msg.PageSize, len(jobs), maxPage)
	if err != nil {
		return nil, err
	}
	return response(&v1.ListJobsResponse{Jobs: jobs[start:end], NextPageToken: next}, nil)
}
func (s *Server) WatchJob(ctx context.Context, req *connect.Request[v1.WatchJobRequest], stream *connect.ServerStream[v1.WatchJobResponse]) error {
	job, err := s.jobs.get(req.Msg.JobId)
	if err != nil {
		return err
	}
	if value, _ := job.snapshot(); !s.jobVisible(ctx, value) {
		return connect.NewError(connect.CodeNotFound, fmt.Errorf("job %s not found", req.Msg.JobId))
	}
	for {
		value, changed := job.snapshot()
		if value.PlacementProfile != "" && !s.jobVisible(ctx, value) {
			return connect.NewError(connect.CodeNotFound, fmt.Errorf("job %s not found", req.Msg.JobId))
		}
		if err := stream.Send(&v1.WatchJobResponse{Job: value}); err != nil {
			return err
		}
		if terminalJob(value.State) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (s *Server) CancelJob(ctx context.Context, req *connect.Request[v1.CancelJobRequest]) (*connect.Response[v1.CancelJobResponse], error) {
	job, err := s.jobs.get(req.Msg.JobId)
	if err != nil {
		if !s.installationAdmin(caller(ctx).principal) {
			return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("cancelling a job requires write on its placement profile or installation admin"))
		}
		return nil, err
	}
	value, _ := job.snapshot()
	if !s.installationAdmin(caller(ctx).principal) {
		if value.PlacementProfile == "" {
			return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("cancelling this job requires installation admin"))
		}
		if err := s.requireTargetLevel(ctx, "cancel placement doctor", model.AccessTarget{Kind: model.AccessTargetPlacementProfile, ID: value.PlacementProfile}, model.AccessWrite); err != nil {
			return nil, err
		}
	}
	job.cancel()
	value, _ = job.snapshot()
	return response(&v1.CancelJobResponse{Job: value}, nil)
}

// partial reports err, with the steps already completed as a partial
// outcome when there are any: an operation that completed nothing reports
// a plain error.
func partial(err error, item string, completed ...string) error {
	if err == nil {
		return nil
	}
	if len(completed) == 0 {
		return rpcError(err)
	}
	ce := rpcError(err)
	var value *connect.Error
	if !errors.As(ce, &value) {
		value = connect.NewError(connect.CodeInternal, err)
	}
	detail, e := connect.NewErrorDetail(&v1.PartialOutcome{ItemId: item, Completed: completed})
	if e == nil {
		value.AddDetail(detail)
	}
	return value
}

// jobVisible reports whether the caller may follow a job it names by ID: an
// item's agent follows the jobs of items it may view, and those of no item,
// such as a repository sync it started.
func (s *Server) jobVisible(ctx context.Context, job *v1.Job) bool {
	if s.installationAdmin(caller(ctx).principal) {
		return true
	}
	if job.PlacementProfile != "" {
		level, err := s.targetAccess(ctx, caller(ctx).principal.String(), model.AccessTarget{Kind: model.AccessTargetPlacementProfile, ID: job.PlacementProfile})
		return err == nil && level >= model.AccessView
	}
	if job.Kind == "collect_slots" || job.Kind == rebuildUsageJob {
		return false
	}
	return job.ItemId == "" || len(s.viewable(ctx, []string{job.ItemId})) == 1
}
