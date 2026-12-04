package model

import (
	"fmt"
	"strings"
	"testing"
)

func TestPromptInputs(t *testing.T) {
	content := "---\ninputs:\n  pr:\n    description: Pull request\n  focus:\n    default: correctness\n---\n{{pr}} {{focus}}"
	lookup := func(string, string) (PromptTemplate, bool, error) { return PromptTemplate{}, false, nil }
	p, err := PlanPromptTemplate(PromptTemplate{Name: "review", Content: content}, "", lookup)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Inputs) != 2 || p.Inputs[0].Default == nil || p.Inputs[1].Description != "Pull request" {
		t.Fatal(p.Inputs)
	}
	out, warnings, err := p.Render(map[string]string{"pr": "{{repo}}"})
	if err != nil || out.Body != "{{repo}} correctness" || len(warnings) != 0 {
		t.Fatalf("%+v %v %v", out, warnings, err)
	}
	for _, values := range []map[string]string{nil, {"pr": "1", "extra": "x"}} {
		if _, _, err := p.Render(values); err == nil {
			t.Fatal("accepted missing/extra input")
		}
	}
	for _, header := range []string{"inputs: {repo: {}}", "inputs: {item.title: {}}", "inputs: {x: {default: '{{repo}}'}}", "inputs: {x: {default: 42}}", "inputs: {x: {default: null}}", "inputs: {x: {unexpected: text}}"} {
		if _, err := PlanPromptTemplate(PromptTemplate{Name: "bad", Content: "---\n" + header + "\n---\nbody"}, "", lookup); err == nil {
			t.Fatal(header)
		}
	}
	if _, err := PlanPromptTemplate(PromptTemplate{Name: "bad", Content: "---\ninputs: {}\n---\n{{intent}}"}, "", lookup); err == nil || !strings.Contains(err.Error(), "bad: undeclared") {
		t.Fatal(err)
	}
	legacy, _ := PlanPromptTemplate(PromptTemplate{Name: "legacy", Content: "{{free}}"}, "", lookup)
	_, warnings, err = legacy.Render(map[string]string{"free": "yes", "extra": "no"})
	if err != nil || len(warnings) != 1 {
		t.Fatal(warnings, err)
	}
}

func TestPromptIncludesLexicalScopeAndSinglePass(t *testing.T) {
	templates := map[string]PromptTemplate{}
	put := func(scope, name, content string) PromptTemplate {
		v := PromptTemplate{Name: name, RepositoryID: scope, Content: content}
		templates[scope+":"+name] = v
		return v
	}
	lookup := func(scope, name string) (PromptTemplate, bool, error) {
		v, ok := templates[scope+":"+name]
		if !ok {
			v, ok = templates[":"+name]
		}
		return v, ok, nil
	}
	put("", "method", "---\ntitle: ignored\ninputs:\n  focus:\n    default: ignored\n---\nGlobal {{focus}}")
	put("repo", "method", "Local {{focus}}")
	global := put("", "wrapper", `{{include "method"}}`)
	local := put("repo", "wrapper", `{{include "method"}}`)
	for _, tc := range []struct {
		root PromptTemplate
		want string
	}{{global, "Global {{inert}}"}, {local, "Local {{inert}}"}, {PromptTemplate{Content: `{{include "method"}}`}, "Local {{inert}}"}} {
		p, err := PlanPromptTemplate(tc.root, "repo", lookup)
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := p.Render(map[string]string{"focus": "{{inert}}"})
		if err != nil || out.Body != tc.want || out.Title != "" || len(p.Sources) != 2 {
			t.Fatal(out, err, p.Sources)
		}
	}
	p, err := PlanPromptTemplate(global, "repo", lookup)
	if err != nil {
		t.Fatal(err)
	}
	if p.Inputs[0].Default != nil || p.Inputs[0].DeclaredIn != "method" {
		t.Fatal(p.Inputs)
	}
	if _, _, err = p.Render(nil); err == nil || !strings.Contains(err.Error(), "method:") {
		t.Fatal(err)
	}
	put("", "unknown", "{{intent}}")
	unknown, err := PlanPromptTemplate(PromptTemplate{Name: "attribution", Content: `{{include "unknown"}}`}, "", lookup)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := unknown.Render(nil); err == nil || !strings.Contains(err.Error(), "unknown: unknown template variable intent") {
		t.Fatal(err)
	}
	// The wrapper, not the included template, supplies the default.
	root := PromptTemplate{Name: "defaults", Content: "---\ninputs:\n  focus:\n    default: security\n---\n{{include \"method\"}}"}
	p, err = PlanPromptTemplate(root, "repo", lookup)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := p.Render(nil)
	if err != nil || out.Body != "Global security" {
		t.Fatal(out, err)
	}
}

func TestPromptIncludesGraphErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		contents []string
		want     string
	}{
		{"missing", []string{`{{include "missing"}}`}, "missing"},
		{"cycle", []string{`{{include "t1"}}`, `{{include "t0"}}`}, "cycle"},
		{"depth", []string{`{{include "t1"}}`, `{{include "t2"}}`, `{{include "t3"}}`, `{{include "t4"}}`, "end"}, "depth"},
		{"dynamic", []string{`{{include method}}`}, "literal"},
		{"nested", []string{`{{include "{{name}}"}}`}, "literal"},
		{"unclosed", []string{`{{include "method"`}, "closing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]PromptTemplate{}
			for i, c := range tc.contents {
				name := fmt.Sprintf("t%d", i)
				values[name] = PromptTemplate{Name: name, Content: c}
			}
			_, err := PlanPromptTemplate(values["t0"], "", func(_, n string) (PromptTemplate, bool, error) { v, ok := values[n]; return v, ok, nil })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatal(err)
			}
		})
	}
}
