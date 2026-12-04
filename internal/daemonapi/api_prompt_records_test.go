package daemonapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

func hashPrompt(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestPromptRevisionSelectionAndRenderRecord(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "revision-facts")
	target, checkout := activeItem(t, f, repo, "Target")
	use := &v1.PromptTemplateUse{Name: "review-facts"}
	content := "---\ntitle: Review\n---\n{{target.revision}} {{target.revision_commit}} {{target.revision_base}}"
	call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: use.Name, Content: "global"}})
	saved := call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: use.Name, RepositoryId: repo, Content: content}}).Template
	// No revision is refused even if the body never asks for revision variables.
	_, err := f.Clients.Items.CreateItem(context.Background(), connect.NewRequest(&v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: &v1.PromptTemplateUse{Inline: "---\ntitle: Review\n---\nplain"}}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "merge request or a captured revision") {
		t.Fatalf("no revision: %v", err)
	}
	first := reviewsCapture(t, f, target.Id, checkout.Claim, "first")
	git(t, checkout.Claim.Path, "commit", "--allow-empty", "-m", "advance")
	second := reviewsCapture(t, f, target.Id, checkout.Claim, "second")
	var savedItemID string
	for _, selected := range []string{"", first.Revision.Id} {
		revision := second.Revision
		if selected != "" {
			revision = first.Revision
		}
		created := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, AboutRevisionId: selected, PromptTemplate: use}).Item
		savedItemID = created.Id
		shown := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: created.Id, IncludeDescription: true})
		want := strings.Join([]string{revision.Id, revision.Commit, revision.BaseCommit}, " ")
		if created.About.Revision != revision.Id || created.CreatedFromCommit != revision.Commit || shown.Description != want {
			t.Fatalf("inconsistent selection: %v body=%q want=%q", created, shown.Description, want)
		}
		record := shown.Item.RenderRecord
		if record == nil || record.BodySha256 != hashPrompt(want) || len(record.Sources) != 1 {
			t.Fatalf("record: %v", record)
		}
		source := record.Sources[0]
		if source.Name != use.Name || source.RepositoryId != repo || source.Revision != saved.Revision || source.Inline || source.ContentSha256 != hashPrompt(content) {
			t.Fatalf("source: %v", source)
		}
	}
	rendered := call(t, f.Clients.PromptTemplates.RenderPromptTemplate, &v1.RenderPromptTemplateRequest{Template: use, AboutItemId: target.Id, AboutRevisionId: first.Revision.Id}).Rendered
	if rendered.Body != strings.Join([]string{first.Revision.Id, first.Revision.Commit, first.Revision.BaseCommit}, " ") {
		t.Fatalf("explicit render: %v", rendered)
	}
	itemFacts := call(t, f.Clients.PromptTemplates.RenderPromptTemplate, &v1.RenderPromptTemplateRequest{Template: &v1.PromptTemplateUse{Inline: "{{item.revision}} {{item.revision_commit}} {{item.revision_base}}"}, ItemId: target.Id}).Rendered
	if itemFacts.Body != strings.Join([]string{second.Revision.Id, second.Revision.Commit, second.Revision.BaseCommit}, " ") || !itemFacts.RenderRecord.Sources[0].Inline {
		t.Fatalf("item revision facts: %v", itemFacts)
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, AboutRevisionId: "r999", PromptTemplate: use})
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, AboutRevisionId: first.Revision.Id, PromptTemplate: use})
	// Editing the template never changes the persisted record.
	call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: use.Name, RepositoryId: repo, Content: "new"}, ExpectedRevision: saved.Revision})
	persisted := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: savedItemID}).Item.RenderRecord
	if persisted.Sources[0].Revision != saved.Revision || persisted.Sources[0].ContentSha256 != hashPrompt(content) {
		t.Fatal("render source changed")
	}
}

func TestPromptAuthorityRefusedByAPI(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "authority")
	for _, field := range []string{"access", "labels", "agent", "model", "reasoning", "upstream"} {
		value := "'{{choice}}'"
		if field == "labels" {
			value = "[" + value + "]"
		}
		use := &v1.PromptTemplateUse{Inline: "---\n" + field + ": " + value + "\n---\nbody", Variables: map[string]string{"choice": "message"}}
		_, err := f.Clients.PromptTemplates.RenderPromptTemplate(context.Background(), connect.NewRequest(&v1.RenderPromptTemplateRequest{RepositoryId: repo, Template: use}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), field) || !strings.Contains(err.Error(), "choice") {
			t.Fatalf("%s: %v", field, err)
		}
		refused(t, connect.CodeInvalidArgument, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "No authority", PromptTemplate: use})
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "bad", Content: "{{include \"method\"}}"}})
}
