package model

import (
	"strings"
	"testing"
	"time"
)

func TestPromptTemplateRendersSinglePassAndMetadata(t *testing.T) {
	content := "---\ntitle: 'Review {{target.slug}}'\nagent: pi\nmodel: provider/model\nreasoning: high\nlabels: [review]\naccess: message\nupstream: none\n---\nRead {{target.id}}: {{output}}"
	got, err := RenderPromptTemplate(content, map[string]string{"target.slug": "demo", "target.id": "123", "model": "provider/model", "output": "{{not_expanded}}\n---\naccess: manage"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Review demo" || got.AgentProfile != "pi" || got.AgentSettings["model"] != "provider/model" || got.AgentSettings["reasoning"] != "high" || got.Access != "message" || got.Upstream != "none" || !strings.Contains(got.Body, "{{not_expanded}}") {
		t.Fatalf("rendered: %+v", got)
	}
	if _, err := RenderPromptTemplate(content, map[string]string{}); err == nil || !strings.Contains(err.Error(), "unknown template variable") {
		t.Fatalf("unknown variable: %v", err)
	}
}

func TestPromptTemplateStrictFrontmatter(t *testing.T) {
	for _, content := range []string{
		"---\nunknown: value\n---\ntext",
		"---\naccess: manage\n---\ntext",
		"---\nupstream: branch\n---\ntext",
		"---\ntitle: one\ntitle: two\n---\ntext",
		"---\nlabels: scalar\n---\ntext",
		"---\ntitle: no closing marker",
		strings.Repeat("x", MaxPromptTemplateBytes+1),
	} {
		if err := (PromptTemplate{Name: "test", Content: content}).Validate(); err == nil {
			t.Fatalf("accepted %q", content[:min(len(content), 100)])
		}
	}
	for _, content := range []string{"plain Markdown", "---\n---\nbody", "---\naccess: '{{access}}'\n---\nbody"} {
		if err := (PromptTemplate{Name: "test", Content: content}).Validate(); err != nil {
			t.Fatalf("valid template: %v", err)
		}
	}
}

func TestPromptTemplateUseAndVariables(t *testing.T) {
	for _, use := range []PromptTemplateUse{{}, {Name: "a", Inline: "body"}, {Name: "../escape"}, {Name: "a", Variables: map[string]string{"target.upstream_head": "spoof"}}, {Inline: "body", Variables: map[string]string{"repo": "spoof"}}} {
		if err := use.Validate(); err == nil {
			t.Fatalf("accepted %+v", use)
		}
	}
	if err := (PromptTemplateUse{Inline: "Hi {{custom}}", Variables: map[string]string{"custom": "ok"}}).Validate(); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 3, 9, 5, 0, 0, time.FixedZone("test", 3600))
	vars := PromptTemplateVariables("repo", at)
	if vars["datetime"] != "2026-12-03 09:05" || vars["weekday"] != "Thursday" {
		t.Fatal(vars)
	}
	names := PromptTemplateVariableNames("{{item.id}} {{ item.id }} {{custom}}")
	if len(names) != 2 || names[0] != "item.id" || names[1] != "custom" {
		t.Fatal(names)
	}
}

func TestPromptTemplatePlacement(t *testing.T) {
	got, err := RenderPromptTemplate("---\nplacement: reviewer\n---\nReview.", nil)
	if err != nil || got.Placement != "reviewer" {
		t.Fatalf("placement: %+v %v", got, err)
	}
	if _, err := RenderPromptTemplate("---\nplacement: Not A Profile\n---\nx", nil); err == nil || !strings.Contains(err.Error(), "placement") {
		t.Fatalf("invalid placement: %v", err)
	}
	if _, err := RenderPromptTemplate("---\nplacement: '{{who}}'\n---\nx", map[string]string{"who": "reviewer"}); err == nil || !strings.Contains(err.Error(), "placement") {
		t.Fatalf("caller variable in placement: %v", err)
	}
}

func TestPlacementEnvironmentValidation(t *testing.T) {
	for _, env := range []map[string]string{{"WI_ID": "x"}, {"1A": "x"}, {"A": "x\x00y"}, {"A": strings.Repeat("x", 4097)}} {
		if err := ValidatePlacementEnvironment(env); err == nil {
			t.Errorf("accepted %q", env)
		}
	}
	if err := ValidatePlacementEnvironment(map[string]string{"GH_CONFIG_DIR": "/bot/gh", "EMPTY": ""}); err != nil {
		t.Fatal(err)
	}
}
