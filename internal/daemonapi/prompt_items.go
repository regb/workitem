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

func (s *Server) renderItemPrompt(ctx context.Context, use *v1.PromptTemplateUse, repositoryID, itemID, aboutItemID string) (*v1.RenderedPromptTemplate, error) {
	content, err := s.promptTemplateContent(ctx, use, repositoryID)
	if err != nil {
		return nil, err
	}
	requested := model.PromptTemplateVariableNames(content)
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
	return s.renderPromptTemplate(ctx, use, repositoryID, variables)
}

// prepareTemplateItem resolves all authorization and template failures before
// creation. A resulting grant is applied only after the durable item exists.
func (s *Server) prepareTemplateItem(ctx context.Context, r *v1.CreateItemRequest, about *model.ItemAbout) (model.AccessLevel, error) {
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
			return model.AccessNone, invalid("about_item_id chooses the target revision or head; base cannot also be set")
		}
		r.Base, about.Revision, err = s.App.PromptItemBase(ctx, r.AboutItemId)
		about.ItemID = target.Manifest.ID
		if err != nil {
			return model.AccessNone, rpcError(err)
		}
	}
	if r.PromptTemplate == nil {
		r.Labels = append(append([]string(nil), r.DefaultLabels...), r.Labels...)
		return model.AccessNone, nil
	}
	rendered, err := s.renderItemPrompt(ctx, r.PromptTemplate, r.RepositoryId, "", r.AboutItemId)
	if err != nil {
		return model.AccessNone, err
	}
	r.Description = rendered.Body
	if r.Title == "" {
		r.Title = rendered.Title
		r.GenerateTitle = r.Title == ""
	}
	if r.AgentProfile == "" {
		r.AgentProfile = rendered.AgentProfile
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
