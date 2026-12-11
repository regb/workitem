package codex

import (
	"context"
	"os"

	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agentdriver/oneshot"
)

// Invoke sends one prompt to the configured model through `codex exec`:
// ephemeral, so no conversation is recorded, read-only, in an empty
// directory, with the prompt on standard input. Codex prints the final
// message on standard output and its progress on standard error. exec has
// no system prompt of its own to replace, so the instructions lead the
// prompt.
func Invoke(ctx context.Context, c Config, request protocol.ModelInvokeRequest) (string, error) {
	if err := request.Validate(); err != nil {
		return "", err
	}
	prompt := request.Prompt
	if request.Instructions != "" {
		prompt = request.Instructions + "\n\n" + prompt
	}
	env := map[string]string{}
	// An account's home: the daemon gives the driver CODEX_HOME for it.
	if home := os.Getenv(homeVariable); home != "" {
		env[homeVariable] = home
	}
	return oneshot.Run(ctx, oneshot.Command{
		Name:  "Codex",
		Path:  c.Executable,
		Stdin: prompt,
		Args: func(string) ([]string, error) {
			args := []string{"exec", "--ephemeral", "--sandbox", "read-only", "--skip-git-repo-check", "--color", "never", "-c", "check_for_update_on_startup=false"}
			if c.Model != "" {
				args = append(args, "--model", c.Model)
			}
			if c.Reasoning != "" {
				args = append(args, "-c", "model_reasoning_effort="+codexReasoning(c.Reasoning))
			}
			for _, override := range c.Overrides {
				args = append(args, "-c", override)
			}
			return append(args, "-"), nil
		},
		Env: env,
	})
}
