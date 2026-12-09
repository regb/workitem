package model

import (
	"fmt"
	"gopkg.in/yaml.v3"
	"regexp"
	"sort"
	"strings"
)

// PromptInput defaults are literal, never template source.
type PromptInput struct {
	Description string  `yaml:"description"`
	Default     *string `yaml:"default"`
}

func (input *PromptInput) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("input must be a mapping")
	}
	seen := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		if seen[key] {
			return fmt.Errorf("duplicate input field %s", key)
		}
		seen[key] = true
		if value.Tag != "!!str" {
			return fmt.Errorf("input %s must be a string", key)
		}
		switch key {
		case "description":
			input.Description = value.Value
		case "default":
			v := value.Value
			input.Default = &v
		default:
			return fmt.Errorf("unknown input field %s", key)
		}
	}
	return nil
}

type PromptInputSummary struct {
	Name        string
	Description string
	Default     *string
	DeclaredIn  string
	Declared    bool
}

type PromptLookup func(repository, name string) (PromptTemplate, bool, error)

type PromptPlan struct {
	Root     RenderedPromptTemplate
	Sources  []PromptTemplate
	Inputs   []PromptInputSummary
	Includes []string
	Body     string
	nodes    []promptNode
}
type promptNode struct{ name, content string }

func isPromptInclude(key string) bool {
	return strings.HasPrefix(key, "include ") || strings.HasPrefix(key, "include\t")
}

var promptIncludeStart = regexp.MustCompile(`\{\{\s*include\s+`)

func validatePromptIncludeSyntax(body string) error {
	for _, location := range promptIncludeStart.FindAllStringIndex(body, -1) {
		tail := body[location[0]+2:]
		end := strings.Index(tail, "}}")
		if end < 0 || !promptInclude.MatchString(strings.TrimSpace(tail[:end])) {
			return fmt.Errorf("include requires a literal template name and closing braces")
		}
	}
	return nil
}

var promptInclude = regexp.MustCompile(`^include\s+"([a-zA-Z0-9][a-zA-Z0-9._-]{0,127})"$`)

// PromptTemplateIncludeNames lists literal direct includes without resolving them.
func PromptTemplateIncludeNames(content string) ([]string, error) {
	parsed, err := parsePromptTemplate(content)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, key := range PromptTemplateVariableNames(parsed.Body) {
		if isPromptInclude(key) {
			names = append(names, promptInclude.FindStringSubmatch(key)[1])
		}
	}
	return names, nil
}

func validatePromptInputs(out RenderedPromptTemplate) error {
	for key, input := range out.Inputs {
		if !promptVariableKey.MatchString(key) || ReservedPromptTemplateVariable(key) {
			return fmt.Errorf("invalid or reserved template input %q", key)
		}
		if input.Default != nil && (strings.Contains(*input.Default, "{{") || strings.Contains(*input.Default, "}}")) {
			return fmt.Errorf("input %s default must be literal", key)
		}
	}
	return nil
}

// PlanPromptTemplate resolves includes lexically. repository is used only for an inline root.
// Included frontmatter has no effect on rendering, except for input declarations.
func PlanPromptTemplate(root PromptTemplate, repository string, lookup PromptLookup) (*PromptPlan, error) {
	p := &PromptPlan{}
	stack := map[string]bool{}
	seen := map[string]bool{}
	inputs := map[string]PromptInputSummary{}
	budget := 4 * MaxPromptTemplateBytes
	var visit func(PromptTemplate, int) (string, error)
	visit = func(t PromptTemplate, depth int) (string, error) {
		name := t.Name
		if name == "" {
			name = "inline"
		}
		fail := func(err error) (string, error) { return "", fmt.Errorf("%s: %w", name, err) }
		budget -= len(t.Content)
		if budget < 0 {
			return fail(fmt.Errorf("expanded template exceeds size limit"))
		}
		if depth > 3 {
			return fail(fmt.Errorf("include depth exceeds 3"))
		}
		id := t.RepositoryID + ":" + t.Name
		if stack[id] {
			return fail(fmt.Errorf("include cycle"))
		}
		stack[id] = true
		defer delete(stack, id)
		parsed, err := parsePromptTemplate(t.Content)
		if err != nil {
			return fail(err)
		}
		if depth == 0 {
			p.Root = parsed
		}
		if !seen[id] {
			p.Sources = append(p.Sources, t)
			seen[id] = true
		}
		keys := make([]string, 0, len(parsed.Inputs))
		for k := range parsed.Inputs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, ok := inputs[k]; !ok {
				v := parsed.Inputs[k]
				def := v.Default
				if depth != 0 {
					def = nil
				}
				inputs[k] = PromptInputSummary{Name: k, Description: v.Description, Default: def, DeclaredIn: name, Declared: true}
			}
		}
		text := parsed.Body
		if depth == 0 {
			text += "\n" + parsed.Title + "\n" + parsed.Description + "\n" + parsed.AgentProfile + "\n" + parsed.Model + "\n" + parsed.Reasoning + "\n" + parsed.Access + "\n" + parsed.Upstream + "\n" + parsed.Placement + "\n" + strings.Join(parsed.Labels, "\n")
		}
		p.nodes = append(p.nodes, promptNode{name, text})
		var expandErr error
		body := promptVariable.ReplaceAllStringFunc(parsed.Body, func(match string) string {
			if expandErr != nil {
				return ""
			}
			key := strings.TrimSpace(promptVariable.FindStringSubmatch(match)[1])
			if !isPromptInclude(key) {
				return match
			}
			m := promptInclude.FindStringSubmatch(key)
			if m == nil {
				expandErr = fmt.Errorf("include requires a literal template name")
				return ""
			}
			scope := t.RepositoryID
			if depth == 0 && t.Name == "" {
				scope = repository
			}
			child, found, e := lookup(scope, m[1])
			if e != nil {
				expandErr = e
				return ""
			}
			if !found {
				expandErr = fmt.Errorf("included template %s not found", m[1])
				return ""
			}
			p.Includes = append(p.Includes, m[1])
			result, e := visit(child, depth+1)
			if e != nil {
				expandErr = e
			}
			return result
		})
		if expandErr != nil {
			return fail(expandErr)
		}
		return body, nil
	}
	var err error
	p.Body, err = visit(root, 0)
	if err != nil {
		return nil, err
	}
	// Free variables remain inputs for legacy templates. Explicit roots reject undeclared variables.
	for _, node := range p.nodes {
		for _, key := range PromptTemplateVariableNames(node.content) {
			if isPromptInclude(key) || ReservedPromptTemplateVariable(key) {
				continue
			}
			if _, ok := inputs[key]; !ok {
				if p.Root.Inputs != nil {
					return nil, fmt.Errorf("%s: undeclared template input %s", node.name, key)
				}
				inputs[key] = PromptInputSummary{Name: key, DeclaredIn: node.name}
			}
		}
	}
	keys := make([]string, 0, len(inputs))
	for k := range inputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p.Inputs = append(p.Inputs, inputs[k])
	}
	return p, nil
}

func promptInputValues(root RenderedPromptTemplate, inputs []PromptInputSummary, values map[string]string) (map[string]string, []string, error) {
	out := map[string]string{}
	for k, v := range values {
		out[k] = v
	}
	if inputs == nil {
		for k, v := range root.Inputs {
			inputs = append(inputs, PromptInputSummary{Name: k, Default: v.Default, Declared: true})
		}
	}
	known := map[string]bool{}
	for _, in := range inputs {
		known[in.Name] = true
		if _, ok := out[in.Name]; !ok {
			if in.Default != nil {
				out[in.Name] = *in.Default
			} else {
				if !in.Declared {
					return nil, nil, fmt.Errorf("%s: unknown template variable %s", in.DeclaredIn, in.Name)
				}
				return nil, nil, fmt.Errorf("%s: required template input %s is missing", in.DeclaredIn, in.Name)
			}
		}
	}
	var warnings []string
	for key := range values {
		if !ReservedPromptTemplateVariable(key) && !known[key] {
			if root.Inputs != nil {
				return nil, nil, fmt.Errorf("undeclared template input %s", key)
			}
			warnings = append(warnings, "unused template variable "+key)
		}
	}
	sort.Strings(warnings)
	return out, warnings, nil
}

func (p *PromptPlan) VariableNames() []string {
	var out []string
	for _, node := range p.nodes {
		out = append(out, PromptTemplateVariableNames(node.content)...)
	}
	return out
}

func (p *PromptPlan) Render(values map[string]string) (RenderedPromptTemplate, []string, error) {
	values, warnings, err := promptInputValues(p.Root, p.Inputs, values)
	if err != nil {
		return RenderedPromptTemplate{}, nil, err
	}
	for _, node := range p.nodes {
		for _, key := range PromptTemplateVariableNames(node.content) {
			if isPromptInclude(key) {
				continue
			}
			if _, ok := values[key]; !ok {
				return RenderedPromptTemplate{}, nil, fmt.Errorf("%s: unknown template variable %s", node.name, key)
			}
		}
	}
	root := p.Root
	root.Body = p.Body
	out, err := renderParsedPrompt(root, values)
	return out, warnings, err
}
