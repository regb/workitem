package daemonapi

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/app"
)

// placementJobLog retains bounded progress even when a driver is noisy.
type placementJobLog struct {
	mu   sync.Mutex
	tail string
	job  *jobRun
}

func (w *placementJobLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(p) > 64<<10 {
		w.tail = string(p[len(p)-(64<<10):])
	} else {
		w.tail += string(p)
		if len(w.tail) > 64<<10 {
			w.tail = w.tail[len(w.tail)-(64<<10):]
		}
	}
	w.job.logTail(w.tail)
	return len(p), nil
}

func (s *Server) CheckPlacementProfile(ctx context.Context, req *connect.Request[v1.CheckPlacementProfileRequest]) (*connect.Response[v1.CheckPlacementProfileResponse], error) {
	if req.Msg.Profile == "" {
		return nil, invalid("profile is required")
	}
	if len(req.Msg.Commands) > 32 {
		return nil, invalid("at most 32 additional commands")
	}
	for _, command := range req.Msg.Commands {
		if len(command) > 256 || strings.TrimSpace(command) == "" || strings.ContainsAny(command, "\x00\n\r") {
			return nil, invalid("invalid command name")
		}
	}
	profile, err := s.resolvePlacementProfile(ctx, req.Msg.Profile, "")
	if err != nil {
		return nil, err
	}
	commands := append([]string(nil), req.Msg.Commands...)
	job := s.startJobTargetKey(ctx, "placement_doctor", "placement_doctor:"+profile.Name, "", "", profile.Name, func(ctx context.Context, j *jobRun) error {
		result, err := s.App.CheckPlacementProfile(ctx, profile.Name, commands, &placementJobLog{job: j}, j.phase)
		if err != nil {
			return err
		}
		out := &v1.PlacementCheckResult{Ok: result.OK, Os: result.OS, Arch: result.Arch}
		for _, check := range result.Checks {
			out.Checks = append(out.Checks, &v1.PlacementCheck{Name: check.Name, Detail: check.Detail, Ok: check.OK, Required: check.Required})
		}
		j.change(func(job *v1.Job) { job.Result = &v1.Job_PlacementCheck{PlacementCheck: out} })
		return nil
	})
	return response(&v1.CheckPlacementProfileResponse{Job: job}, nil)
}
func (s *Server) CollectSlots(ctx context.Context, req *connect.Request[v1.CollectSlotsRequest]) (*connect.Response[v1.CollectSlotsResponse], error) {
	if !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("collecting slots requires installation admin"))
	}
	collect := app.CollectOptions{Profile: req.Msg.Profile, RepositoryID: req.Msg.RepositoryId}
	if collect.RepositoryID != "" && collect.Profile == "" {
		return nil, invalid("a repository limits the warm slots of a profile: name the profile too")
	}
	if collect.Profile != "" {
		profiles, err := s.App.LoadPlacementProfiles(ctx)
		if err != nil {
			return nil, rpcError(err)
		}
		if _, ok := profiles.Find(collect.Profile); !ok {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("placement profile %q not found", collect.Profile))
		}
	}
	if collect.RepositoryID != "" {
		if _, err := s.repo(ctx, collect.RepositoryID); err != nil {
			return nil, rpcError(err)
		}
	}
	job := s.startJob(ctx, "collect_slots", "", "", func(ctx context.Context, j *jobRun) error {
		destroyed, warnings, err := s.App.CollectPlacementSlots(ctx, collect, &placementJobLog{job: j}, j.phase)
		j.change(func(job *v1.Job) { job.Warnings = append(job.Warnings, warnings...) })
		if err != nil {
			return err
		}
		j.change(func(job *v1.Job) {
			job.Result = &v1.Job_CollectSlots{CollectSlots: &v1.CollectSlotsResult{Destroyed: destroyed}}
		})
		return nil
	})
	return response(&v1.CollectSlotsResponse{Job: job}, nil)
}
