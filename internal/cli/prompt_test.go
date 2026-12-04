package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
)

func TestPromptVariables(t *testing.T) {
	values, err := parsePromptVariables([]string{"focus=a=b", "empty="})
	if err != nil || values["focus"] != "a=b" || values["empty"] != "" {
		t.Fatalf("%v %v", values, err)
	}
	for _, entries := range [][]string{{"missing"}, {"=value"}, {" key=value"}, {"key=a", "key=b"}, {"target.id=custom"}, {"bad-key=x"}, {"other.key=x"}} {
		if _, err := parsePromptVariables(entries); err == nil {
			t.Fatalf("accepted %v", entries)
		}
	}
}

func TestPromptCLIManagement(t *testing.T) {
	f := newClientFixture(t)
	path := filepath.Join(t.TempDir(), "template.md")
	source := "---\ntitle: Review {{focus}}\n---\nCheck {{focus}}.\n"
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	f.run(t, "prompt", "add", "review", "--file", path)
	if got := f.run(t, "prompt", "show", "review"); got != "input focus (required, from review): \n\n"+source {
		t.Fatalf("%q", got)
	}
	f.cfg.Stdin = strings.NewReader("Repository version")
	f.run(t, "prompt", "add", "review", "--repo", f.repo, "--stdin")
	if got := f.run(t, "prompt", "show", "review", "--repo", f.repo); got != "Repository version" {
		t.Fatal(got)
	}
	if got := f.run(t, "prompt", "list", "--repo", f.repo); strings.Count(got, "review") != 1 {
		t.Fatal(got)
	}
	f.cfg.Stdin = strings.NewReader("Updated")
	f.run(t, "prompt", "edit", "review", "--repo", f.repo, "--stdin")
	f.run(t, "prompt", "remove", "review", "--repo", f.repo)
	if got := f.run(t, "prompt", "show", "review", "--repo", f.repo); got != "input focus (required, from review): \n\n"+source {
		t.Fatal(got)
	}
	f.run(t, "prompt", "remove", "review")
}

func TestPromptCLIInputsAndExpansion(t *testing.T) {
	f := newClientFixture(t)
	f.cfg.Stdin = strings.NewReader("---\ninputs:\n  focus:\n    description: What to review\n    default: ignored\n---\nCheck {{focus}} in {{repo}}")
	f.run(t, "prompt", "add", "method", "--stdin")
	f.cfg.Stdin = strings.NewReader(`{{include "method"}}`)
	f.run(t, "prompt", "add", "wrapper", "--stdin")
	if got := f.run(t, "prompt", "show", "wrapper"); !strings.Contains(got, "input focus (required, from method): What to review") {
		t.Fatal(got)
	}
	if got := f.run(t, "prompt", "show", "wrapper", "--expanded", "--repo", f.repo, "--var", "focus={{inert}}"); got != "Check {{inert}} in test" {
		t.Fatal(got)
	}
	var rendered v1.RenderPromptTemplateResponse
	f.decode(t, f.run(t, "prompt", "show", "wrapper", "--expanded", "--var", "focus=tests", "--json"), &rendered)
	if len(rendered.Rendered.RenderRecord.Sources) != 2 {
		t.Fatal(&rendered)
	}
	if code := Run(context.Background(), []string{"prompt", "remove", "method"}, f.cfg); code == ExitOK {
		t.Fatal("deleted included method")
	}
	f.run(t, "prompt", "remove", "method", "--force")
	if code := Run(context.Background(), []string{"prompt", "show", "wrapper", "--var", "focus=tests"}, f.cfg); code == ExitOK {
		t.Fatal("accepted --var without --expanded")
	}
	// A template about an item previews with that item's target variables.
	target := f.create(t, "Parser fix")
	f.cfg.Stdin = strings.NewReader("About {{target.title}} ({{target.id}})")
	f.run(t, "prompt", "add", "about", "--stdin")
	if got := f.run(t, "prompt", "show", "about", "--expanded", "--about", target.Id); got != "About Parser fix ("+target.Id+")" {
		t.Fatal(got)
	}
	if code := Run(context.Background(), []string{"prompt", "show", "about", "--about", target.Id}, f.cfg); code == ExitOK {
		t.Fatal("accepted --about without --expanded")
	}
}

type captureTemplateItems struct {
	corev1connect.ItemServiceClient
	create func(*v1.CreateItemRequest)
}

func (c captureTemplateItems) CreateItem(_ context.Context, r *connect.Request[v1.CreateItemRequest]) (*connect.Response[v1.CreateItemResponse], error) {
	c.create(r.Msg)
	return connect.NewResponse(&v1.CreateItemResponse{Item: &v1.Item{Id: "created", Title: "Created"}}), nil
}

func TestNewTemplateRequestPreservesDefaults(t *testing.T) {
	f := newClientFixture(t)
	f.cfg.GlobalConfig.Item.Defaults.Labels = []string{"default"}
	f.cfg.API.Items = captureTemplateItems{ItemServiceClient: f.cfg.API.Items, create: func(r *v1.CreateItemRequest) {
		if r.PromptTemplate.GetName() != "review" || r.PromptTemplate.Variables["focus"] != "{{literal}}" || r.Title != "" || r.Description != "" || r.AgentProfile != "" {
			t.Fatal(r)
		}
		if strings.Join(r.Labels, ",") != "explicit" || strings.Join(r.DefaultLabels, ",") != "default" {
			t.Fatal(r)
		}
		if r.Upstream == nil {
			t.Fatal("explicit integration upstream lost")
		}
	}}
	f.run(t, "new", "--repo", f.repo, "--prompt-template", "review", "--var", "focus={{literal}}", "--label", "explicit", "--no-upstream", "--json")
}

func TestStartTemplateDoesNotSuppressMessage(t *testing.T) {
	f := newClientFixture(t)
	item := f.create(t, "Start")
	f.cfg.API.Lifecycle = captureLifecycle{LifecycleServiceClient: f.cfg.API.Lifecycle, start: func(_ context.Context, r *connect.Request[v1.StartItemRequest]) (*connect.Response[v1.StartItemResponse], error) {
		if r.Msg.Start.SendNothing || r.Msg.Start.PromptTemplate.GetName() != "continue" || r.Msg.Start.PromptTemplate.Variables["focus"] != "tests" {
			t.Fatal(r.Msg)
		}
		return connect.NewResponse(&v1.StartItemResponse{Item: item}), nil
	}}
	f.run(t, "start", item.Id, "--prompt-template", "continue", "--var", "focus=tests", "--json")
}

func TestSendTemplatePassesReferenceToDaemon(t *testing.T) {
	f := newClientFixture(t)
	item := f.create(t, "Send")
	f.cfg.API.Agents = captureAgents{send: func(_ context.Context, r *connect.Request[v1.SendMessageRequest]) (*connect.Response[v1.SendMessageResponse], error) {
		if r.Msg.Text != "" || r.Msg.PromptTemplate.GetName() != "follow-up" || r.Msg.PromptTemplate.Variables["focus"] != "tests" {
			t.Fatal(r.Msg)
		}
		return connect.NewResponse(&v1.SendMessageResponse{}), nil
	}}
	f.run(t, "send", item.Id, "--prompt-template", "follow-up", "--var", "focus=tests", "--json")
}

func TestScheduleTemplateInputs(t *testing.T) {
	f := newClientFixture(t)
	f.cfg.Stdin = strings.NewReader("Triage {{focus}}")
	f.run(t, "prompt", "add", "triage", "--stdin")
	var saved v1.PutScheduleResponse
	f.decode(t, f.run(t, "schedule", "add", "--repo", f.repo, "--in", "2h", "--prompt-template", "triage", "--var", "focus=CI", "--disabled", "--json"), &saved)
	if saved.Schedule.Template.GetName() != "triage" || saved.Schedule.Template.Variables["focus"] != "CI" {
		t.Fatal(saved.Schedule)
	}
	f.cfg.Stdin = strings.NewReader("---\ntitle: Inline\n---\nCheck {{focus}}")
	f.decode(t, f.run(t, "schedule", "edit", saved.Schedule.Id, "--stdin", "--var", "focus=tests", "--json"), &saved)
	if saved.Schedule.Template.GetName() != "" || !strings.Contains(saved.Schedule.Template.GetInline(), "title: Inline") || saved.Schedule.Template.Variables["focus"] != "tests" {
		t.Fatal(saved.Schedule)
	}
}

func TestTemplateInputConflicts(t *testing.T) {
	f := newClientFixture(t)
	for _, args := range [][]string{
		{"new", "--var", "focus=x", "--title", "test"},
		{"new", "--prompt-template", "review", "--prompt", "raw"},
		{"start", "anything", "--prompt-template", "review", "--send-nothing"},
		{"send", "anything", "--prompt-template", "review", "raw"},
		{"schedule", "add", "--prompt-template", "review", "--prompt", "raw"},
	} {
		f.errs.Reset()
		if code := Run(context.Background(), args, f.cfg); code != ExitUsage {
			t.Fatalf("%v: %d %s", args, code, f.errs)
		}
	}
}
