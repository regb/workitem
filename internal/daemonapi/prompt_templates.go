package daemonapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

func (s *Server) promptTemplateMessage(t model.PromptTemplate) *v1.PromptTemplate {
	out := &v1.PromptTemplate{Name: t.Name, RepositoryId: t.RepositoryID, Content: t.Content, Revision: t.Revision}
	plan, err := s.Core.Database().PlanPromptTemplate(t, t.RepositoryID)
	if err == nil {
		out.Description, out.Includes = plan.Root.Description, plan.Includes
		for _, input := range plan.Inputs {
			out.Inputs = append(out.Inputs, &v1.PromptTemplateInput{Name: input.Name, Description: input.Description, Default: input.Default, Required: input.Default == nil, DeclaredIn: input.DeclaredIn})
		}
	}
	return out
}

func (s *Server) templateRepository(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	if !model.ValidID(id) {
		return invalid("invalid repository_id")
	}
	if err := s.requireTargetLevel(ctx, "prompt templates", model.AccessTarget{Kind: model.AccessTargetRepository, ID: id}, model.AccessView); err != nil {
		return err
	}
	_, err := s.repo(ctx, id)
	return err
}

func (s *Server) ListPromptTemplates(ctx context.Context, req *connect.Request[v1.ListPromptTemplatesRequest]) (*connect.Response[v1.ListPromptTemplatesResponse], error) {
	if err := s.templateRepository(ctx, req.Msg.RepositoryId); err != nil {
		return nil, err
	}
	values, err := s.Core.Database().ListPromptTemplates(req.Msg.RepositoryId)
	if err != nil {
		return nil, rpcError(err)
	}
	out := &v1.ListPromptTemplatesResponse{Templates: []*v1.PromptTemplate{}}
	for _, t := range values {
		out.Templates = append(out.Templates, s.promptTemplateMessage(t))
	}
	return response(out, nil)
}

func (s *Server) GetPromptTemplate(ctx context.Context, req *connect.Request[v1.GetPromptTemplateRequest]) (*connect.Response[v1.GetPromptTemplateResponse], error) {
	if err := s.templateRepository(ctx, req.Msg.RepositoryId); err != nil {
		return nil, err
	}
	t, found, err := s.Core.Database().PromptTemplate(req.Msg.RepositoryId, req.Msg.Name, req.Msg.Exact)
	if err != nil {
		return nil, rpcError(err)
	}
	if !found {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no prompt template %s", req.Msg.Name))
	}
	return response(&v1.GetPromptTemplateResponse{Template: s.promptTemplateMessage(t)}, nil)
}

func (s *Server) PutPromptTemplate(ctx context.Context, req *connect.Request[v1.PutPromptTemplateRequest]) (*connect.Response[v1.PutPromptTemplateResponse], error) {
	t := req.Msg.Template
	if t == nil {
		return nil, invalid("template is required")
	}
	if err := s.templateRepository(ctx, t.RepositoryId); err != nil {
		return nil, err
	}
	value := model.PromptTemplate{Name: t.Name, RepositoryID: t.RepositoryId, Content: t.Content}
	if err := value.Validate(); err != nil {
		return nil, invalid(err.Error())
	}
	saved, err := s.Core.Database().PutPromptTemplate(value, req.Msg.ExpectedRevision)
	if err != nil {
		return nil, rpcError(err)
	}
	out := &v1.PutPromptTemplateResponse{Template: s.promptTemplateMessage(saved)}
	schedules, err := s.Core.Database().ListSchedules()
	if err != nil {
		out.Warnings = append(out.Warnings, "saved template, but could not check schedules: "+err.Error())
		return response(out, nil)
	}
	for _, schedule := range schedules {
		source, err := s.promptTemplateSource(ctx, scheduleTemplateMessage(schedule.Template), schedule.RepositoryID)
		if err != nil {
			continue
		}
		plan, err := s.Core.Database().PlanPromptTemplate(source, schedule.RepositoryID)
		if err != nil {
			continue
		}
		for _, used := range plan.Sources {
			if used.Name == saved.Name && used.RepositoryID == saved.RepositoryID {
				if _, err := s.renderScheduleTemplate(ctx, schedule, time.Now()); err != nil {
					out.Warnings = append(out.Warnings, fmt.Sprintf("schedule %s: %v", schedule.ID, err))
				}
				break
			}
		}
	}
	return response(out, nil)
}

func (s *Server) DeletePromptTemplate(ctx context.Context, req *connect.Request[v1.DeletePromptTemplateRequest]) (*connect.Response[v1.DeletePromptTemplateResponse], error) {
	if err := s.templateRepository(ctx, req.Msg.RepositoryId); err != nil {
		return nil, err
	}
	err := s.Core.Database().DeletePromptTemplate(req.Msg.RepositoryId, req.Msg.Name, req.Msg.ExpectedRevision, req.Msg.Force)
	return response(&v1.DeletePromptTemplateResponse{}, rpcError(err))
}

func (s *Server) promptTemplateSource(ctx context.Context, use *v1.PromptTemplateUse, repoID string) (model.PromptTemplate, error) {
	if use == nil {
		return model.PromptTemplate{}, invalid("template is required")
	}
	value := model.PromptTemplateUse{Name: use.Name, Inline: use.Inline, Variables: use.Variables}
	if err := value.Validate(); err != nil {
		return model.PromptTemplate{}, invalid(err.Error())
	}
	if err := s.templateRepository(ctx, repoID); err != nil {
		return model.PromptTemplate{}, err
	}
	if use.Inline != "" {
		return model.PromptTemplate{Content: use.Inline}, nil
	}
	t, found, err := s.Core.Database().PromptTemplate(repoID, use.Name, false)
	if err != nil {
		return model.PromptTemplate{}, rpcError(err)
	}
	if !found {
		return model.PromptTemplate{}, connect.NewError(connect.CodeNotFound, fmt.Errorf("no prompt template %s", use.Name))
	}
	return t, nil
}

func (s *Server) renderPromptTemplate(ctx context.Context, use *v1.PromptTemplateUse, repoID string, variables map[string]string) (*v1.RenderedPromptTemplate, error) {
	source, err := s.promptTemplateSource(ctx, use, repoID)
	if err != nil {
		return nil, err
	}
	return s.renderPromptSource(ctx, use, repoID, variables, source)
}

func (s *Server) renderPromptSource(ctx context.Context, use *v1.PromptTemplateUse, repoID string, variables map[string]string, source model.PromptTemplate) (*v1.RenderedPromptTemplate, error) {
	plan, err := s.Core.Database().PlanPromptTemplate(source, repoID)
	if err != nil {
		return nil, invalid(err.Error())
	}
	return s.renderPromptPlan(ctx, use, repoID, variables, plan)
}

func (s *Server) renderPromptPlan(ctx context.Context, use *v1.PromptTemplateUse, repoID string, variables map[string]string, plan *model.PromptPlan) (*v1.RenderedPromptTemplate, error) {
	repoName := ""
	if repoID != "" {
		repo, err := s.repo(ctx, repoID)
		if err != nil {
			return nil, err
		}
		repoName = repo.Name
	}
	values := model.PromptTemplateVariables(repoName, time.Now())
	for k, v := range variables {
		values[k] = v
	}
	for k, v := range use.Variables {
		values[k] = v
	}
	out, warnings, err := plan.Render(values)
	if err != nil {
		return nil, invalid(err.Error())
	}
	sources := make([]*v1.PromptRenderSource, 0, len(plan.Sources))
	for i, t := range plan.Sources {
		sources = append(sources, &v1.PromptRenderSource{Name: t.Name, RepositoryId: t.RepositoryID, Revision: t.Revision, Inline: i == 0 && use.Inline != "", ContentSha256: promptHash(t.Content)})
	}
	return &v1.RenderedPromptTemplate{Warnings: warnings, Body: out.Body, Title: out.Title, Description: out.Description, AgentProfile: out.AgentProfile, AgentSettings: out.AgentSettings, Labels: out.Labels, Access: out.Access, Upstream: out.Upstream, Placement: out.Placement, Environment: out.Environment, RenderRecord: &v1.PromptRenderRecord{Sources: sources, BodySha256: promptHash(out.Body)}}, nil
}

func promptHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func (s *Server) RenderPromptTemplate(ctx context.Context, req *connect.Request[v1.RenderPromptTemplateRequest]) (*connect.Response[v1.RenderPromptTemplateResponse], error) {
	repositoryID := req.Msg.RepositoryId
	for _, itemID := range []string{req.Msg.ItemId, req.Msg.AboutItemId} {
		if itemID == "" {
			continue
		}
		if err := s.requireLevel(ctx, "render prompt template", itemID, model.AccessView); err != nil {
			return nil, err
		}
		item, err := s.canonical(ctx, itemID, 0)
		if err != nil {
			return nil, err
		}
		if repositoryID != "" && repositoryID != item.Manifest.Repository.ID {
			return nil, invalid("template context items must belong to the selected repository")
		}
		repositoryID = item.Manifest.Repository.ID
	}
	rendered, err := s.renderItemPrompt(ctx, req.Msg.Template, repositoryID, req.Msg.ItemId, req.Msg.AboutItemId, req.Msg.AboutRevisionId)
	return response(&v1.RenderPromptTemplateResponse{Rendered: rendered}, err)
}
