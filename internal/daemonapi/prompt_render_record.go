package daemonapi

import (
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

func promptRenderRecordModel(record *v1.PromptRenderRecord) model.PromptRenderRecord {
	out := model.PromptRenderRecord{BodySHA256: record.BodySha256}
	for _, source := range record.Sources {
		out.Sources = append(out.Sources, model.PromptRenderSource{Name: source.Name, RepositoryID: source.RepositoryId, Revision: source.Revision, Inline: source.Inline, ContentSHA256: source.ContentSha256})
	}
	return out
}

func promptRenderRecordMessage(record *model.PromptRenderRecord) *v1.PromptRenderRecord {
	if record == nil {
		return nil
	}
	out := &v1.PromptRenderRecord{BodySha256: record.BodySHA256}
	for _, source := range record.Sources {
		out.Sources = append(out.Sources, &v1.PromptRenderSource{Name: source.Name, RepositoryId: source.RepositoryID, Revision: source.Revision, Inline: source.Inline, ContentSha256: source.ContentSHA256})
	}
	return out
}
