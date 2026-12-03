package model

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const MaxPromptTemplateBytes = 1 << 20

// PromptTemplate is daemon-owned Markdown, optionally scoped to a repository.
type PromptTemplate struct {
	Name         string `json:"name"`
	RepositoryID string `json:"repository_id,omitempty"`
	Content      string `json:"content"`
	Revision     uint32 `json:"revision"`
}

type PromptTemplateUse struct {
	Name      string            `json:"name,omitempty"`
	Inline    string            `json:"inline,omitempty"`
	Variables map[string]string `json:"variables,omitempty"`
}

type RenderedPromptTemplate struct {
	Body          string
	Title         string            `yaml:"title"`
	Description   string            `yaml:"description"`
	AgentProfile  string            `yaml:"agent"`
	Model         string            `yaml:"model"`
	Reasoning     string            `yaml:"reasoning"`
	AgentSettings map[string]string `yaml:"-"`
	Labels        []string          `yaml:"labels"`
	Access        string            `yaml:"access"`
	Upstream      string            `yaml:"upstream"`
}

var promptTemplateName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
var promptVariable = regexp.MustCompile(`\{\{\s*([^{}]+?)\s*\}\}`)

func (t PromptTemplate) Validate() error {
	if !promptTemplateName.MatchString(t.Name) {
		return fmt.Errorf("template name must contain letters, digits, dots, underscores or hyphens and start with a letter or digit")
	}
	if t.RepositoryID != "" && !ValidID(t.RepositoryID) {
		return fmt.Errorf("invalid template repository_id")
	}
	parsed, err := parsePromptTemplate(t.Content)
	if err != nil {
		return err
	}
	return validatePromptTemplateDefaults(parsed, true)
}

func (u PromptTemplateUse) Validate() error {
	if (u.Name == "") == (u.Inline == "") {
		return fmt.Errorf("select exactly one template name or inline template")
	}
	if u.Name != "" && !promptTemplateName.MatchString(u.Name) {
		return fmt.Errorf("invalid template name")
	}
	for key := range u.Variables {
		if ReservedPromptTemplateVariable(key) {
			return fmt.Errorf("template variable %q is reserved", key)
		}
	}
	if u.Inline != "" {
		parsed, err := parsePromptTemplate(u.Inline)
		if err != nil {
			return err
		}
		return validatePromptTemplateDefaults(parsed, true)
	}
	return nil
}

func parsePromptTemplate(content string) (RenderedPromptTemplate, error) {
	var out RenderedPromptTemplate
	if len(content) > MaxPromptTemplateBytes {
		return out, fmt.Errorf("template exceeds %d bytes", MaxPromptTemplateBytes)
	}
	out.Body = content
	if strings.HasPrefix(content, "---\n") || strings.HasPrefix(content, "---\r\n") {
		lines := strings.Split(content, "\n")
		end := -1
		for i := 1; i < len(lines); i++ {
			if strings.TrimSuffix(lines[i], "\r") == "---" {
				end = i
				break
			}
		}
		if end < 0 {
			return out, fmt.Errorf("template frontmatter has no closing ---")
		}
		header := strings.Join(lines[1:end], "\n")
		// Decode only declared metadata, never body or derived settings.
		var meta struct {
			Title       string   `yaml:"title"`
			Description string   `yaml:"description"`
			Agent       string   `yaml:"agent"`
			Model       string   `yaml:"model"`
			Reasoning   string   `yaml:"reasoning"`
			Labels      []string `yaml:"labels"`
			Access      string   `yaml:"access"`
			Upstream    string   `yaml:"upstream"`
		}
		dec := yaml.NewDecoder(strings.NewReader(header))
		dec.KnownFields(true)
		if err := dec.Decode(&meta); err != nil && err != io.EOF {
			return out, fmt.Errorf("template frontmatter: %w", err)
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			return out, fmt.Errorf("template frontmatter must be one YAML document")
		}
		out = RenderedPromptTemplate{Body: strings.Join(lines[end+1:], "\n"), Title: meta.Title, Description: meta.Description, AgentProfile: meta.Agent, Model: meta.Model, Reasoning: meta.Reasoning, Labels: meta.Labels, Access: meta.Access, Upstream: meta.Upstream}
	}
	return out, nil
}

// RenderPromptTemplate substitutes each original placeholder once, after parsing
// YAML so variable values cannot introduce metadata or change its structure.
func RenderPromptTemplate(content string, variables map[string]string) (RenderedPromptTemplate, error) {
	out, err := parsePromptTemplate(content)
	if err != nil {
		return out, err
	}
	expand := func(s string) string {
		return promptVariable.ReplaceAllStringFunc(s, func(match string) string {
			name := strings.TrimSpace(promptVariable.FindStringSubmatch(match)[1])
			value, ok := variables[name]
			if !ok && err == nil {
				err = fmt.Errorf("unknown template variable %q", name)
			}
			return value
		})
	}
	out.Body, out.Title, out.Description = expand(out.Body), expand(out.Title), expand(out.Description)
	out.AgentProfile, out.Model, out.Reasoning = expand(out.AgentProfile), expand(out.Model), expand(out.Reasoning)
	out.Access, out.Upstream = expand(out.Access), expand(out.Upstream)
	for i := range out.Labels {
		out.Labels[i] = expand(out.Labels[i])
	}
	if err != nil {
		return out, err
	}
	if err := validatePromptTemplateDefaults(out, false); err != nil {
		return out, err
	}
	out.Labels, err = NormalizeLabels(out.Labels)
	out.AgentSettings = map[string]string{}
	if out.Model != "" {
		out.AgentSettings["model"] = out.Model
	}
	if out.Reasoning != "" {
		out.AgentSettings["reasoning"] = out.Reasoning
	}
	return out, err
}

func validatePromptTemplateDefaults(out RenderedPromptTemplate, placeholders bool) error {
	unresolved := func(s string) bool { return placeholders && promptVariable.MatchString(s) }
	if out.Access != "" && out.Access != "view" && out.Access != "message" && !unresolved(out.Access) {
		return fmt.Errorf("template access must be view or message")
	}
	if out.Upstream != "" && out.Upstream != "none" && out.Upstream != "default" && !unresolved(out.Upstream) {
		return fmt.Errorf("template upstream must be none or default")
	}
	return nil
}

func ReservedPromptTemplateVariable(name string) bool {
	if strings.HasPrefix(name, "item.") || strings.HasPrefix(name, "target.") {
		return true
	}
	switch name {
	case "repo", "date", "time", "datetime", "weekday":
		return true
	}
	return false
}

// PromptTemplateVariableNames returns placeholder names without expanding values.
func PromptTemplateVariableNames(content string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, match := range promptVariable.FindAllStringSubmatch(content, -1) {
		name := strings.TrimSpace(match[1])
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func PromptTemplateVariables(repo string, at time.Time) map[string]string {
	return map[string]string{"repo": repo, "date": at.Format("2006-01-02"), "time": at.Format("15:04"), "datetime": at.Format("2006-01-02 15:04"), "weekday": at.Weekday().String()}
}
