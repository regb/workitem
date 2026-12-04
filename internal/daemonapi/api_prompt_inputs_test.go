package daemonapi_test

import (
	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"strings"
	"testing"
)

func TestPromptInputsIncludesSaveDeleteAndSchedules(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "inputs")
	put := func(scope, name, content string) *v1.PutPromptTemplateResponse {
		return call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{RepositoryId: scope, Name: name, Content: content}})
	}
	put("", "method", "---\ninputs:\n  focus:\n    description: What to review\n    default: ignored\n---\nReview {{focus}} in {{repo}}")
	put(repo, "method", "Local {{focus}}")
	root := put("", "review", "---\ninputs:\n  focus:\n    default: correctness\n---\n{{include \"method\"}}")
	if len(root.Template.Inputs) != 1 || root.Template.Inputs[0].Required || root.Template.Inputs[0].GetDefault() != "correctness" || len(root.Template.Includes) != 1 {
		t.Fatal(root)
	}
	rendered := call(t, f.Clients.PromptTemplates.RenderPromptTemplate, &v1.RenderPromptTemplateRequest{RepositoryId: repo, Template: &v1.PromptTemplateUse{Name: "review"}}).Rendered
	if rendered.Body != "Review correctness in inputs" || len(rendered.RenderRecord.Sources) != 2 || rendered.RenderRecord.Sources[1].RepositoryId != "" {
		t.Fatal(rendered)
	}
	put("", "inherited", `{{include "method"}}`)
	shown := call(t, f.Clients.PromptTemplates.GetPromptTemplate, &v1.GetPromptTemplateRequest{Name: "inherited"}).Template
	if len(shown.Inputs) != 1 || !shown.Inputs[0].Required || shown.Inputs[0].DeclaredIn != "method" || shown.Inputs[0].Description != "What to review" {
		t.Fatal(shown)
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.PromptTemplates.RenderPromptTemplate, &v1.RenderPromptTemplateRequest{Template: &v1.PromptTemplateUse{Name: "review", Variables: map[string]string{"extra": "x"}}})
	for _, content := range []string{`{{include "missing"}}`, `{{include "review"}}`, "---\ninputs: {}\n---\n{{undeclared}}"} {
		refused(t, connect.CodeInvalidArgument, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "review", Content: content}})
	}
	// Failed graph validation must leave both content and revision unchanged.
	current := call(t, f.Clients.PromptTemplates.GetPromptTemplate, &v1.GetPromptTemplateRequest{Name: "review"}).Template
	if current.Revision != root.Template.Revision || current.Content != root.Template.Content {
		t.Fatal(current)
	}
	_, err := f.Clients.PromptTemplates.DeletePromptTemplate(t.Context(), connect.NewRequest(&v1.DeletePromptTemplateRequest{Name: "method"}))
	if err == nil || !strings.Contains(err.Error(), "review") {
		t.Fatal(err)
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: &v1.Schedule{RepositoryId: repo, Cron: "@daily", Template: &v1.PromptTemplateUse{Name: "inherited"}}})
	schedule := call(t, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: &v1.Schedule{RepositoryId: repo, Cron: "@daily", Template: &v1.PromptTemplateUse{Name: "review"}}}).Schedule
	changed := put("", "review", "---\ninputs:\n  focus: {}\n---\n{{include \"method\"}}")
	if len(changed.Warnings) != 1 || !strings.Contains(changed.Warnings[0], schedule.Id) {
		t.Fatal(changed.Warnings)
	}
	call(t, f.Clients.PromptTemplates.DeletePromptTemplate, &v1.DeletePromptTemplateRequest{Name: "method", Force: true})
	refused(t, connect.CodeInvalidArgument, f.Clients.PromptTemplates.RenderPromptTemplate, &v1.RenderPromptTemplateRequest{Template: &v1.PromptTemplateUse{Name: "review"}})
	// A forced deletion must not prevent saving unrelated templates.
	put("", "unrelated", "plain")
}

func TestPromptSendStartUseRecordedTargetRevision(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "follow-up")
	target, checkout := activeItem(t, f, repo, "Target")
	first := reviewsCapture(t, f, target.Id, checkout.Claim, "first").Revision
	use := &v1.PromptTemplateUse{Inline: "---\ntitle: Reviewer\n---\nReview"}
	reviewer := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, AboutRevisionId: first.Id, PromptTemplate: use}).Item
	git(t, checkout.Claim.Path, "commit", "--allow-empty", "-m", "advance")
	reviewsCapture(t, f, target.Id, checkout.Claim, "second")
	call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "facts", Content: "{{target.id}} {{target.revision}} {{target.revision_commit}} {{target.revision_base}}"}})
	follow := &v1.PromptTemplateUse{Inline: `{{item.id}} {{include "facts"}}`}
	want := strings.Join([]string{reviewer.Id, target.Id, first.Id, first.Commit, first.BaseCommit}, " ")
	started := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: reviewer.Id, Start: &v1.StartOptions{Mode: v1.AgentMode_AGENT_MODE_HEADLESS, PromptTemplate: follow}})
	if started.RenderRecord.BodySha256 != hashPrompt(want) || len(started.RenderRecord.Sources) != 2 {
		t.Fatal(started)
	}
	apitest.Wait(t, f.Clients, started.Job)
	if history := apitest.WaitHistory(t, f.Clients, reviewer.Id, 2); messageText(history[0]) != want {
		t.Fatal(history)
	}
	lifecycleSettled(t, f, reviewer.Id)
	sent := call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: reviewer.Id, PromptTemplate: follow, ClientMessageId: "target-follow-up"})
	if sent.RenderRecord.BodySha256 != hashPrompt(want) || len(sent.RenderRecord.Sources) != 2 {
		t.Fatal(sent)
	}
	eventually(t, "target follow-up", func() bool {
		history := call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: reviewer.Id}).Messages
		return len(history) >= 4 && strings.Contains(messageText(history[len(history)-1]), want)
	})
	ordinary := newItem(t, f, repo, "ordinary")
	refused(t, connect.CodeInvalidArgument, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: ordinary.Id, Start: &v1.StartOptions{Mode: v1.AgentMode_AGENT_MODE_HEADLESS, PromptTemplate: follow}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: ordinary.Id, PromptTemplate: follow})
}
