package model

import (
	"fmt"
	"strings"
	"testing"
)

func TestPromptAuthorityFieldsUseOnlyBuiltins(t *testing.T) {
	for _, field := range []string{"access", "labels", "agent", "model", "reasoning", "upstream"} {
		t.Run(field, func(t *testing.T) {
			value := "'{{choice}}'"
			if field == "labels" {
				value = "[" + value + "]"
			}
			content := fmt.Sprintf("---\n%s: %s\n---\n{{choice}}", field, value)
			_, err := RenderPromptTemplate(content, map[string]string{"choice": "message"})
			if err == nil || !strings.Contains(err.Error(), field) || !strings.Contains(err.Error(), "choice") {
				t.Fatalf("authority: %v", err)
			}
		})
	}
	out, err := RenderPromptTemplate("---\naccess: '{{item.title}}'\nlabels: ['{{repo}}']\nmodel: '{{target.title}}'\ntitle: '{{custom}}'\n---\n{{custom}}", map[string]string{"item.title": "message", "repo": "test", "target.title": "provider/model", "custom": "{{repo}}"})
	if err != nil || out.Access != "message" || out.Model != "provider/model" || out.Title != "{{repo}}" || out.Body != "{{repo}}" {
		t.Fatalf("builtins and single pass: %+v %v", out, err)
	}
}

func TestPromptVariableKeyGrammar(t *testing.T) {
	for _, key := range []string{"", "hyphen-key", "other.key", "include \"method\"", "key value", "item.nested.key", "target.-key", "é"} {
		if err := (PromptTemplate{Name: "test", Content: "{{" + key + "}}"}).Validate(); err == nil && key != `include "method"` {
			t.Errorf("saved key %q", key)
		}
		if err := (PromptTemplateUse{Name: "test", Variables: map[string]string{key: "x"}}).Validate(); err == nil {
			t.Errorf("caller key %q", key)
		}
	}
	for _, key := range []string{"abc", "_", "key2", "42", "item.revision_commit", "target.revision_base"} {
		if err := (PromptTemplate{Name: "test", Content: "{{" + key + "}}"}).Validate(); err != nil {
			t.Errorf("%q: %v", key, err)
		}
	}
}
