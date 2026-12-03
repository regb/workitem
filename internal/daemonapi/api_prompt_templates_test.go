package daemonapi_test

import (
	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"testing"
)

func TestPromptTemplateAgentPermissions(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	home := f.Repository(t, "home")
	other := f.Repository(t, "other")
	parent, _ := activeItem(t, f, home, "parent")
	agent, _ := f.AgentClients(t, parent.Id)
	call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "test", Content: "global"}})
	if len(call(t, agent.PromptTemplates.ListPromptTemplates, &v1.ListPromptTemplatesRequest{}).Templates) != 1 {
		t.Fatal("agent cannot read global templates")
	}
	_, err := agent.PromptTemplates.PutPromptTemplate(t.Context(), connect.NewRequest(&v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "bad", Content: "body"}}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("agent mutation: %v", err)
	}
	_, err = agent.PromptTemplates.ListPromptTemplates(t.Context(), connect.NewRequest(&v1.ListPromptTemplatesRequest{RepositoryId: other}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("other repository: %v", err)
	}
	call(t, agent.PromptTemplates.RenderPromptTemplate, &v1.RenderPromptTemplateRequest{RepositoryId: home, Template: &v1.PromptTemplateUse{Name: "test"}})
}

func TestPromptTemplatesCRUDRenderAndShadow(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "templates")
	put := func(scope, content string) *v1.PromptTemplate {
		t.Helper()
		return call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "review", RepositoryId: scope, Content: content}}).Template
	}
	put("", "global {{repo}}")
	local := put(repo, "---\ntitle: 'Review {{who}}'\naccess: view\n---\nHello {{who}} in {{repo}}")
	templates := call(t, f.Clients.PromptTemplates.ListPromptTemplates, &v1.ListPromptTemplatesRequest{RepositoryId: repo}).Templates
	if len(templates) != 1 || templates[0].RepositoryId != repo {
		t.Fatal(templates)
	}
	rendered := call(t, f.Clients.PromptTemplates.RenderPromptTemplate, &v1.RenderPromptTemplateRequest{RepositoryId: repo, Template: &v1.PromptTemplateUse{Name: "review", Variables: map[string]string{"who": "{{literal}}"}}}).Rendered
	if rendered.Body != "Hello {{literal}} in templates" || rendered.Title != "Review {{literal}}" {
		t.Fatal(rendered)
	}
	_, err := f.Clients.PromptTemplates.PutPromptTemplate(t.Context(), connect.NewRequest(&v1.PutPromptTemplateRequest{Template: local, ExpectedRevision: 99}))
	if connect.CodeOf(err) != connect.CodeAborted {
		t.Fatalf("stale edit: %v", err)
	}
	_, err = f.Clients.PromptTemplates.RenderPromptTemplate(t.Context(), connect.NewRequest(&v1.RenderPromptTemplateRequest{RepositoryId: repo, Template: &v1.PromptTemplateUse{Name: "review"}}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("missing variable: %v", err)
	}
	_, err = f.Clients.PromptTemplates.RenderPromptTemplate(t.Context(), connect.NewRequest(&v1.RenderPromptTemplateRequest{Template: &v1.PromptTemplateUse{Inline: "{{repo}}", Variables: map[string]string{"repo": "spoof"}}}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("reserved variable: %v", err)
	}
	call(t, f.Clients.PromptTemplates.DeletePromptTemplate, &v1.DeletePromptTemplateRequest{Name: "review", RepositoryId: repo, ExpectedRevision: local.Revision})
	inherited := call(t, f.Clients.PromptTemplates.GetPromptTemplate, &v1.GetPromptTemplateRequest{Name: "review", RepositoryId: repo}).Template
	if inherited.RepositoryId != "" {
		t.Fatal(inherited)
	}
}
