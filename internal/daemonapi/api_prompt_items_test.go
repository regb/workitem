package daemonapi_test

import (
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

func TestPromptTemplatesCreateItemsAndOverrideDefaults(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "templates")
	call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "task", Content: "---\ntitle: 'Task {{topic}}'\nagent: test\nmodel: template/model\nreasoning: high\nlabels: [template]\n---\nDo {{topic}} in {{repo}}. {{literal}}"}})
	use := &v1.PromptTemplateUse{Name: "task", Variables: map[string]string{"topic": "work", "literal": "{{not_expanded}}"}}
	created := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, PromptTemplate: use, DefaultLabels: []string{"inherited"}, RequestId: "template-task"}).Item
	shown := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: created.Id, IncludeDescription: true})
	if created.Title != "Task work" || created.AgentProfile != "test" || created.AgentSettings["model"] != "template/model" || created.AgentSettings["reasoning"] != "high" || !slices.Contains(created.Labels, "template") || !slices.Contains(created.Labels, "inherited") || shown.Description != "Do work in templates. {{not_expanded}}" {
		t.Fatalf("template item: %v description=%q", created, shown.Description)
	}
	if retry := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, PromptTemplate: use, RequestId: "template-task"}).Item; retry.Id != created.Id {
		t.Fatal("template creation was not idempotent")
	}
	override := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, PromptTemplate: use, Title: "Explicit", Labels: []string{"explicit"}, AgentProfile: "test", AgentSettings: map[string]string{"model": "explicit/model", "reasoning": "low"}}).Item
	if override.Title != "Explicit" || !slices.Equal(override.Labels, []string{"explicit"}) || override.AgentSettings["model"] != "explicit/model" || override.AgentSettings["reasoning"] != "low" {
		t.Fatalf("overrides: %v", override)
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, PromptTemplate: &v1.PromptTemplateUse{Inline: "{{missing}}"}})
}

func TestPromptAboutUsesSnapshotsAndGrantRules(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "review-template")
	target, checkout := activeItem(t, f, repo, "Code under review")
	git(t, checkout.Claim.Path, "commit", "--allow-empty", "-m", "target advances")
	call(t, f.Clients.PromptTemplates.PutPromptTemplate, &v1.PutPromptTemplateRequest{Template: &v1.PromptTemplate{Name: "review", Content: "---\ntitle: 'Review {{target.slug}}'\naccess: message\nupstream: none\n---\n{{target.id}} {{target.revision}} {{target.head}} {{target.created_from}} {{target.merge_base}} {{target.upstream_head}} {{target.revision_commit}} {{target.revision_base}}"}})
	use := &v1.PromptTemplateUse{Name: "review"}
	// A target without any captured revision is refused.
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use})
	first := reviewsCapture(t, f, target.Id, checkout.Claim, "first")
	git(t, checkout.Claim.Path, "commit", "--allow-empty", "-m", "later head")
	workspacesWrite(t, checkout, "later.txt", "later\n") // a new HEAD alone is the same content
	second := reviewsCapture(t, f, target.Id, checkout.Claim, "second")
	if first.Revision.Commit == second.Revision.Commit {
		t.Fatal("expected distinct snapshots")
	}
	latest := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use}).Item
	if latest.CreatedFromCommit != second.Revision.Commit || latest.About.GetItemId() != target.Id || latest.About.GetRevision() != second.Revision.Id {
		t.Fatalf("without a request, about must use latest captured revision: %v", latest)
	}
	// An outstanding request wins over a later independently captured revision.
	call(t, f.Clients.Reviews.SetReviewIntent, &v1.SetReviewIntentRequest{ItemId: target.Id, OperationId: "review-request", Kind: v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW})
	request := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: target.Id}).Item.MergeRequest
	git(t, checkout.Claim.Path, "commit", "--allow-empty", "-m", "after request")
	workspacesWrite(t, checkout, "after.txt", "after\n")
	third := reviewsCapture(t, f, target.Id, checkout.Claim, "third")
	if third.Revision.Id == request.RevisionId {
		t.Fatal("expected a later capture")
	}
	revisions := call(t, f.Clients.Reviews.ListReviewRevisions, &v1.ListReviewRevisionsRequest{ItemId: target.Id}).Revisions
	requestCommit := ""
	for _, revision := range revisions {
		if revision.Id == request.RevisionId {
			requestCommit = revision.Commit
		}
	}
	actor, _ := f.AgentClients(t, target.Id)
	child := call(t, actor.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use}).Item
	if child.Repository.Id != repo || child.CreatedFromCommit != requestCommit || child.Upstream != nil || child.Owner != "item:"+target.Id || child.About.GetItemId() != target.Id || child.About.GetRevision() != request.RevisionId {
		t.Fatalf("about item: %v request commit=%s", child, requestCommit)
	}
	shown := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: child.Id, IncludeDescription: true})
	wantBody := strings.Join([]string{target.Id, request.RevisionId, git(t, checkout.Claim.Path, "rev-parse", "HEAD"), target.CreatedFromCommit, target.CreatedFromCommit, target.CreatedFromCommit, requestCommit, target.CreatedFromCommit}, " ")
	if shown.Item.About.GetItemId() != target.Id || shown.Item.About.GetRevision() != request.RevisionId {
		t.Fatalf("persisted about: %v", shown.Item.About)
	}
	if shown.Description != wantBody {
		t.Fatalf("about variables: %q, want %q", shown.Description, wantBody)
	}
	entries := call(t, f.Clients.Items.ListAccess, &v1.ListAccessRequest{}).Entries
	if !slices.ContainsFunc(entries, func(e *v1.AccessEntry) bool {
		return e.Subject == "item:"+child.Id && e.Target.GetId() == target.Id && e.Level == v1.AccessLevel_ACCESS_LEVEL_MESSAGE
	}) {
		t.Fatalf("template access not granted: %v", entries)
	}
	// Access may be passed to a delegation only at a level the creator holds.
	outsider := newItem(t, f, repo, "Outsider")
	other, _ := f.AgentClients(t, outsider.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + outsider.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: target.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_VIEW})
	refused(t, connect.CodePermissionDenied, other.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use})
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.CreateItem, &v1.CreateItemRequest{AboutItemId: target.Id, PromptTemplate: use, Base: "main"})
}

func TestPromptTemplatesStartAndSend(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "prompt-agents")
	created := call(t, f.Clients.Lifecycle.CreateAndStartItem, &v1.CreateAndStartItemRequest{Item: &v1.CreateItemRequest{RepositoryId: repo, PromptTemplate: &v1.PromptTemplateUse{Inline: "---\ntitle: Templated start\n---\nFirst {{repo}}"}}, Start: &v1.StartOptions{Mode: v1.AgentMode_AGENT_MODE_HEADLESS}})
	apitest.Wait(t, f.Clients, created.Job)
	history := apitest.WaitHistory(t, f.Clients, created.Item.Id, 2)
	if messageText(history[0]) != "First prompt-agents" {
		t.Fatalf("initial template prompt: %v", history)
	}
	lifecycleSettled(t, f, created.Item.Id)
	sent := call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: created.Item.Id, PromptTemplate: &v1.PromptTemplateUse{Inline: "Send {{item.id}} {{item.title}}"}, ClientMessageId: "template-send"})
	if sent.RenderRecord == nil || sent.RenderRecord.BodySha256 != hashPrompt("Send "+created.Item.Id+" Templated start") || !sent.RenderRecord.Sources[0].Inline {
		t.Fatalf("send render record: %v", sent.RenderRecord)
	}
	eventually(t, "templated send answer", func() bool {
		history = call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: created.Item.Id}).Messages
		return len(history) >= 4 && strings.Contains(messageText(history[len(history)-1]), "Echo: Send "+created.Item.Id+" Templated start")
	})
	lifecycleSettled(t, f, created.Item.Id)
	backlog := newItem(t, f, repo, "Start template")
	started := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: backlog.Id, Start: &v1.StartOptions{Mode: v1.AgentMode_AGENT_MODE_HEADLESS, PromptTemplate: &v1.PromptTemplateUse{Inline: "Start {{item.id}} {{item.title}}"}}})
	if started.RenderRecord == nil || started.RenderRecord.BodySha256 != hashPrompt("Start "+backlog.Id+" Start template") || !started.RenderRecord.Sources[0].Inline {
		t.Fatalf("start render record: %v", started.RenderRecord)
	}
	apitest.Wait(t, f.Clients, started.Job)
	if history := apitest.WaitHistory(t, f.Clients, backlog.Id, 2); messageText(history[0]) != "Start "+backlog.Id+" Start template" {
		t.Fatalf("start template: %v", history)
	}
}
