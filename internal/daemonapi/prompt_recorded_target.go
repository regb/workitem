package daemonapi

import (
	"context"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

func (s *Server) renderRecordedItemPrompt(ctx context.Context, use *v1.PromptTemplateUse, repositoryID, itemID string, about *model.ItemAbout) (*v1.RenderedPromptTemplate, error) {
	if about == nil {
		return s.renderItemPrompt(ctx, use, repositoryID, itemID, "", "")
	}
	if err := s.requireLevel(ctx, "render prompt target", about.ItemID, model.AccessView); err != nil {
		return nil, err
	}
	return s.renderItemPrompt(ctx, use, repositoryID, itemID, about.ItemID, about.Revision)
}
