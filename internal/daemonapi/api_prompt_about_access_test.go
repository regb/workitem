package daemonapi_test

import (
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

func TestPromptAboutRequiresRepositoryWriteAndCanUseTargetHead(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	originRepo := f.Repository(t, "origin")
	targetRepo := f.Repository(t, "target")
	origin := newItem(t, f, originRepo, "Creator")
	target, checkout := activeItem(t, f, targetRepo, "Target without revision")
	git(t, checkout.Claim.Path, "commit", "--allow-empty", "-m", "target head")
	actor, _ := f.AgentClients(t, origin.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + origin.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: target.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	use := &v1.PromptTemplateUse{Inline: "---\ntitle: About target\naccess: message\n---\n{{target.id}} {{target.head}}"}
	// Access to the target item is not permission to file work in its repository.
	refused(t, connect.CodePermissionDenied, actor.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use})
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + origin.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_REPOSITORY, Id: targetRepo}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	refused(t, connect.CodeInvalidArgument, actor.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use})
	captured := reviewsCapture(t, f, target.Id, checkout.Claim, "target-capture")
	created := call(t, actor.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use}).Item
	if created.Repository.Id != targetRepo || created.CreatedFromCommit != captured.Revision.Commit || created.Upstream != nil {
		t.Fatalf("cross-repository about item: %v", created)
	}
	refused(t, connect.CodeInvalidArgument, actor.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: originRepo, AboutItemId: target.Id, PromptTemplate: use})
}

func TestPromptRenderInfersRepositoryScopeFromContext(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "context")
	item := newItem(t, f, repo, "Context title")
	call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "scoped", Content: "global"}})
	call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "scoped", RepositoryId: repo, Content: "{{repo}} {{item.title}}"}})
	rendered := call(t, f.Clients.PromptTemplates.RenderPromptTemplate, &v1.RenderPromptTemplateRequest{Template: &v1.PromptTemplateUse{Name: "scoped"}, ItemId: item.Id}).Rendered
	if rendered.Body != "context Context title" {
		t.Fatalf("inferred repository scope: %v", rendered)
	}
	other := f.Repository(t, "other")
	refused(t, connect.CodeInvalidArgument, f.Clients.PromptTemplates.RenderPromptTemplate, &v1.RenderPromptTemplateRequest{Template: &v1.PromptTemplateUse{Name: "scoped"}, ItemId: item.Id, RepositoryId: other})
}
