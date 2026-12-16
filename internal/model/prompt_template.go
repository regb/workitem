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

type PromptRenderSource struct {
	Name          string `json:"name,omitempty"`
	RepositoryID  string `json:"repository_id,omitempty"`
	Revision      uint32 `json:"revision,omitempty"`
	Inline        bool   `json:"inline,omitempty"`
	ContentSHA256 string `json:"content_sha256"`
}

type PromptRenderRecord struct {
	Sources    []PromptRenderSource `json:"sources"`
	BodySHA256 string               `json:"body_sha256"`
}

type PromptTemplateUse struct {
	Name      string            `json:"name,omitempty"`
	Inline    string            `json:"inline,omitempty"`
	Variables map[string]string `json:"variables,omitempty"`
}

type RenderedPromptTemplate struct {
	Body          string
	Inputs        map[string]PromptInput `yaml:"inputs"`
	Title         string                 `yaml:"title"`
	Description   string                 `yaml:"description"`
	AgentProfile  string                 `yaml:"agent"`
	Model         string                 `yaml:"model"`
	Reasoning     string                 `yaml:"reasoning"`
	AgentSettings map[string]string      `yaml:"-"`
	Labels        []string               `yaml:"labels"`
	Access        string                 `yaml:"access"`
	Upstream      string                 `yaml:"upstream"`
	// Placement is the placement profile its items are created with.
	Placement string `yaml:"placement"`
	// Environment is the repository environment its items are created with.
	Environment string `yaml:"environment"`
}

var promptTemplateName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
var promptVariableKey = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
var promptBuiltinKey = regexp.MustCompile(`^(item|target)\.[A-Za-z0-9_]+$`)

func ValidPromptVariableKey(key string) bool {
	return promptVariableKey.MatchString(key) || promptBuiltinKey.MatchString(key)
}

var promptVariable = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)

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
		if !promptVariableKey.MatchString(key) {
			return fmt.Errorf("invalid template variable key %q: use letters, digits and underscores", key)
		}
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
			Inputs      yaml.Node `yaml:"inputs"`
			Title       string    `yaml:"title"`
			Description string    `yaml:"description"`
			Agent       string    `yaml:"agent"`
			Model       string    `yaml:"model"`
			Reasoning   string    `yaml:"reasoning"`
			Labels      []string  `yaml:"labels"`
			Access      string    `yaml:"access"`
			Upstream    string    `yaml:"upstream"`
			Placement   string    `yaml:"placement"`
			Environment string    `yaml:"environment"`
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
		var inputs map[string]PromptInput
		if meta.Inputs.Kind != 0 {
			if meta.Inputs.Kind != yaml.MappingNode {
				return out, fmt.Errorf("template inputs must be a mapping")
			}
			for i := 1; i < len(meta.Inputs.Content); i += 2 {
				if meta.Inputs.Content[i].Kind != yaml.MappingNode {
					return out, fmt.Errorf("template input must be a mapping")
				}
			}
			if err := meta.Inputs.Decode(&inputs); err != nil {
				return out, fmt.Errorf("template inputs: %w", err)
			}
		}
		out = RenderedPromptTemplate{Inputs: inputs, Body: strings.Join(lines[end+1:], "\n"), Title: meta.Title, Description: meta.Description, AgentProfile: meta.Agent, Model: meta.Model, Reasoning: meta.Reasoning, Labels: meta.Labels, Access: meta.Access, Upstream: meta.Upstream, Placement: meta.Placement, Environment: meta.Environment}
	}
	metadata := strings.Join([]string{out.Title, out.Description, out.AgentProfile, out.Model, out.Reasoning, out.Access, out.Upstream, out.Placement, out.Environment, strings.Join(out.Labels, "\n")}, "\n")
	if err := validatePromptIncludeSyntax(out.Body); err != nil {
		return out, err
	}
	if promptIncludeStart.MatchString(metadata) {
		return out, fmt.Errorf("includes are allowed only in the template body")
	}
	for _, key := range PromptTemplateVariableNames(out.Body + "\n" + metadata) {
		if isPromptInclude(key) {
			if !promptInclude.MatchString(key) {
				return out, fmt.Errorf("include requires a literal template name")
			}
		} else if !ValidPromptVariableKey(key) {
			return out, fmt.Errorf("invalid template variable key %q", key)
		}
	}
	for _, key := range PromptTemplateVariableNames(metadata) {
		if isPromptInclude(key) {
			return out, fmt.Errorf("includes are allowed only in the template body")
		}
	}
	if err := validatePromptInputs(out); err != nil {
		return out, err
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
	variables, _, err = promptInputValues(out, nil, variables)
	if err != nil {
		return out, err
	}
	return renderParsedPrompt(out, variables)
}

func renderParsedPrompt(out RenderedPromptTemplate, variables map[string]string) (RenderedPromptTemplate, error) {
	out.Labels = append([]string(nil), out.Labels...)
	var err error
	for field, value := range map[string]string{"access": out.Access, "labels": strings.Join(out.Labels, "\n"), "agent": out.AgentProfile, "model": out.Model, "reasoning": out.Reasoning, "upstream": out.Upstream, "placement": out.Placement, "environment": out.Environment} {
		for _, key := range PromptTemplateVariableNames(value) {
			if !ReservedPromptTemplateVariable(key) {
				return out, fmt.Errorf("template field %s cannot use caller variable %q; only built-in variables are allowed", field, key)
			}
		}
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
	out.Access, out.Upstream, out.Placement, out.Environment = expand(out.Access), expand(out.Upstream), expand(out.Placement), expand(out.Environment)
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
	if out.Placement != "" && !ValidPlacementProfileName(out.Placement) && out.Placement != ExecutorLocal && !unresolved(out.Placement) {
		return fmt.Errorf("template placement must name a placement profile")
	}
	if out.Environment != "" && !ValidEnvironmentName(out.Environment) && !unresolved(out.Environment) {
		return fmt.Errorf("template environment must name a repository environment")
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
