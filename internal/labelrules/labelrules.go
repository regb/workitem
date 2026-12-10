// Package labelrules merges the label filters a client sends with list
// queries: config list.labels, then WI_LIST_LABELS, then command-line rules.
package labelrules

import (
	"fmt"
	"strings"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

// Effective merges the three sources by precedence. A later rule replaces
// only the same normalized label; the token ! clears the rules so far.
func Effective(configRules []string, env map[string]string, cliRules []string) (map[string]bool, error) {
	rules := map[string]bool{}
	if err := apply(rules, configRules, "config"); err != nil {
		return nil, err
	}
	if raw, ok := env["WI_LIST_LABELS"]; ok {
		if err := apply(rules, []string{raw}, "WI_LIST_LABELS"); err != nil {
			return nil, err
		}
	}
	if err := apply(rules, cliRules, "--label"); err != nil {
		return nil, err
	}
	return rules, nil
}

func apply(effective map[string]bool, values []string, source string) error {
	for _, value := range values {
		for _, token := range strings.Split(value, ",") {
			token = strings.TrimSpace(token)
			if token == "" {
				continue
			}
			if token == "!" {
				clear(effective)
				continue
			}
			include := true
			if token[0] == '+' || token[0] == '-' {
				include = token[0] != '-'
				token = strings.TrimSpace(token[1:])
			}
			label, err := model.NormalizeLabel(token)
			if err != nil {
				return fmt.Errorf("invalid %s label rule %q: %w", source, token, err)
			}
			effective[label] = include
		}
	}
	return nil
}

// API turns label filters into the API's label rules.
func API(rules map[string]bool) []*v1.LabelRule {
	out := []*v1.LabelRule{}
	for label, include := range rules {
		rule := &v1.LabelRule{}
		if include {
			rule.Rule = &v1.LabelRule_Require{Require: label}
		} else {
			rule.Rule = &v1.LabelRule_Exclude{Exclude: label}
		}
		out = append(out, rule)
	}
	return out
}
