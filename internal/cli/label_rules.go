package cli

import "github.com/regb/workitem/internal/labelrules"

func effectiveListLabelRules(configRules []string, env map[string]string, cliRules []string) (map[string]bool, error) {
	return labelrules.Effective(configRules, env, cliRules)
}
