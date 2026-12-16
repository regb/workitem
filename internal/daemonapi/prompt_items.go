package daemonapi

import (
	"context"
	"fmt"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
	"github.com/regb/workitem/internal/model"
)

func (s *Server) promptItemVariables(ctx context.Context, itemID, prefix string, requested []string) (map[string]string, error) {
	if err := s.requireLevel(ctx, corev1connect.PromptTemplateServiceRenderPromptTemplateProcedure, itemID, model.AccessView); err != nil {
		return nil, err
	}
	values, err := s.App.PromptItemVariables(ctx, itemID, prefix, requested)
	return values, rpcError(err)
}

func (s *Server) promptContextVariables(ctx context.Context, itemID, aboutItemID string) (map[string]string, error) {
	variables := map[string]string{}
	for prefix, item := range map[string]string{"item": itemID, "target": aboutItemID} {
		if item == "" {
			continue
		}
		values, err := s.promptItemVariables(ctx, item, prefix, nil)
		if err != nil {
			return nil, err
		}
		for key, value := range values {
			variables[key] = value
		}
	}
	return variables, nil
}

func (s *Server) renderItemPrompt(ctx context.Context, use *v1.PromptTemplateUse, repositoryID, itemID, aboutItemID, aboutRevisionID string) (*v1.RenderedPromptTemplate, error) {
	facts := map[string]string{}
	if aboutRevisionID != "" {
		if aboutItemID == "" {
			return nil, invalid("about_revision_id requires about_item_id")
		}
		var err error
		facts, err = s.App.PromptRevisionFacts(ctx, aboutItemID, "target", aboutRevisionID)
		if err != nil {
			return nil, invalid(err.Error())
		}
	}
	return s.renderItemPromptFacts(ctx, use, repositoryID, itemID, aboutItemID, facts)
}

func (s *Server) renderItemPromptFacts(ctx context.Context, use *v1.PromptTemplateUse, repositoryID, itemID, aboutItemID string, facts map[string]string) (*v1.RenderedPromptTemplate, error) {
	source, err := s.promptTemplateSource(ctx, use, repositoryID)
	if err != nil {
		return nil, err
	}
	plan, err := s.Core.Database().PlanPromptTemplate(source, repositoryID)
	if err != nil {
		return nil, invalid(err.Error())
	}
	requested := plan.VariableNames()
	// Fixed revision facts also choose the creation base and about record.
	// Do not load a second revision while resolving the remaining branch facts.
	filtered := []string{}
	for _, key := range requested {
		if _, fixed := facts[key]; !fixed {
			filtered = append(filtered, key)
		}
	}
	requested = filtered
	variables := map[string]string{}
	for prefix, item := range map[string]string{"item": itemID, "target": aboutItemID} {
		if item == "" {
			continue
		}
		values, err := s.promptItemVariables(ctx, item, prefix, requested)
		if err != nil {
			return nil, err
		}
		for key, value := range values {
			variables[key] = value
		}
	}
	for key, value := range facts {
		variables[key] = value
	}
	return s.renderPromptPlan(ctx, use, repositoryID, variables, plan)
}

// prepareTemplateItem resolves all authorization and template failures before
// creation. A resulting grant is applied only after the durable item exists.
func (s *Server) prepareTemplateItem(ctx context.Context, r *v1.CreateItemRequest, about *model.ItemAbout, record *model.PromptRenderRecord, warnings *[]string) (model.AccessLevel, error) {
	facts := map[string]string{}
	if r.AboutRevisionId != "" && r.AboutItemId == "" {
		return model.AccessNone, invalid("about_revision_id requires about_item_id")
	}
	if r.AboutItemId != "" {
		if r.PromptTemplate == nil {
			return model.AccessNone, invalid("about_item_id requires a prompt template")
		}
		if err := s.requireLevel(ctx, corev1connect.ItemServiceCreateItemProcedure, r.AboutItemId, model.AccessView); err != nil {
			return model.AccessNone, err
		}
		target, err := s.canonical(ctx, r.AboutItemId, 0)
		if err != nil {
			return model.AccessNone, err
		}
		if r.RepositoryId != "" && r.RepositoryId != target.Manifest.Repository.ID {
			return model.AccessNone, invalid("an item about another item must use the target's repository")
		}
		r.RepositoryId = target.Manifest.Repository.ID
		if err := s.requireTargetLevel(ctx, corev1connect.ItemServiceCreateItemProcedure, model.AccessTarget{Kind: model.AccessTargetRepository, ID: r.RepositoryId}, model.AccessWrite); err != nil {
			return model.AccessNone, err
		}
		if r.Base != "" {
			return model.AccessNone, invalid("about_item_id chooses the target revision; base cannot also be set")
		}
		facts, err = s.App.PromptRevisionFacts(ctx, target.Manifest.ID, "target", r.AboutRevisionId)
		if err != nil {
			return model.AccessNone, invalid(err.Error())
		}
		if facts["target.revision"] == "" {
			return model.AccessNone, invalid("target item needs a merge request or a captured revision")
		}
		r.Base, about.Revision = facts["target.revision_commit"], facts["target.revision"]
		about.ItemID = target.Manifest.ID
	}
	if r.PromptTemplate == nil {
		r.Labels = append(append([]string(nil), r.DefaultLabels...), r.Labels...)
		return model.AccessNone, nil
	}
	rendered, err := s.renderItemPromptFacts(ctx, r.PromptTemplate, r.RepositoryId, "", r.AboutItemId, facts)
	if err != nil {
		return model.AccessNone, err
	}
	*record = promptRenderRecordModel(rendered.RenderRecord)
	*warnings = rendered.Warnings
	r.Description = rendered.Body
	if r.Title == "" {
		r.Title = rendered.Title
		r.GenerateTitle = r.Title == ""
	}
	if r.AgentProfile == "" {
		r.AgentProfile = rendered.AgentProfile
	}
	if r.PlacementProfile == "" {
		r.PlacementProfile = rendered.Placement
	}
	if r.Environment == "" {
		r.Environment = rendered.Environment
	}
	settings := map[string]string{}
	for key, value := range rendered.AgentSettings {
		settings[key] = value
	}
	for key, value := range r.AgentSettings {
		settings[key] = value
	}
	r.AgentSettings = settings
	if len(r.Labels) == 0 {
		r.Labels = rendered.Labels
	}
	r.Labels = append(append([]string(nil), r.DefaultLabels...), r.Labels...)
	if r.Upstream == nil && rendered.Upstream == "none" {
		r.Upstream = &v1.ItemUpstream{}
	}
	level := model.AccessNone
	if r.AboutItemId != "" && rendered.Access != "" {
		level, err = model.ParseAccessLevel(rendered.Access)
		if err != nil || level != model.AccessView && level != model.AccessMessage {
			return model.AccessNone, invalid("a template may grant only view or message on its target")
		}
		has, err := s.itemAccess(ctx, caller(ctx).principal.String(), r.AboutItemId)
		if err != nil {
			return model.AccessNone, err
		}
		if !model.MayGrantAccess(has, level, caller(ctx).principal.item()) {
			return model.AccessNone, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("template requests %s on target %s, but you have %s; granting it requires manage, or passing view/message you hold to your own delegation", level, r.AboutItemId, has))
		}
	}
	return level, nil
}
