package cli

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

type promptFlags struct {
	name      string
	variables repeatFlag
}

func addPromptFlags(fs *flag.FlagSet) *promptFlags {
	p := &promptFlags{}
	fs.StringVar(&p.name, "prompt-template", "", "named prompt template")
	fs.Var(&p.variables, "var", "template variable KEY=VALUE; repeatable")
	return p
}

func (p *promptFlags) selection() (*v1.PromptTemplateUse, error) {
	if p.name == "" {
		if len(p.variables) > 0 {
			return nil, usageErr{errors.New("--var requires --prompt-template")}
		}
		return nil, nil
	}
	variables, err := parsePromptVariables(p.variables)
	if err != nil {
		return nil, err
	}
	return &v1.PromptTemplateUse{Name: p.name, Variables: variables}, nil
}

func parsePromptVariables(entries []string) (map[string]string, error) {
	values := map[string]string{}
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(key) == "" || strings.TrimSpace(key) != key {
			return nil, usageErr{fmt.Errorf("invalid --var %q: expected KEY=VALUE", entry)}
		}
		if !model.ValidPromptVariableKey(key) || model.ReservedPromptTemplateVariable(key) || strings.Contains(key, ".") {
			return nil, usageErr{fmt.Errorf("invalid --var key %q: use non-reserved letters, digits and underscores", key)}
		}
		if _, exists := values[key]; exists {
			return nil, usageErr{fmt.Errorf("duplicate --var key %q", key)}
		}
		values[key] = value
	}
	return values, nil
}

func visitedFlags(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}
