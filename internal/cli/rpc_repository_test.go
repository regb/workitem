package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/apitransport"
)

func TestRepoArgumentErrorsUseDocumentedUsage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{strings.Fields("files add project certs/dev.pem --bogus"), "wi repo files add [NAME] PATH [--from FILE|-]"},
		{strings.Fields("files add certs/dev.pem --from"), "wi repo files add [NAME] PATH [--from FILE|-]"},
		{strings.Fields("files list project extra"), "wi repo files list [NAME]"},
		{strings.Fields("files cat"), "wi repo files cat [NAME] PATH"},
		{strings.Fields("env set project"), "wi repo env set [NAME] KEY=VALUE..."},
		{strings.Fields("env set project PORT=8080 missing-equals"), "wi repo env set [NAME] KEY=VALUE..."},
		{strings.Fields("env unset project A B"), "wi repo env unset [NAME] KEY"},
		{strings.Fields("env list project --show-values=maybe"), "wi repo env list [NAME] [--show-values]"},
		{strings.Fields("settings set plugins.direnv.load"), "wi repo settings set [NAME] plugins.PLUGIN.OPTION VALUE"},
		{strings.Fields("upstream project --clear --branch main"), "wi repo upstream [NAME] --clear"},
		{strings.Fields("rename"), "wi repo rename [OLD] NEW"},
		{strings.Fields("list project"), "wi repo list [--all]"},
		{strings.Fields("show project extra"), "wi repo show [NAME]"},
		{strings.Fields("archive project extra"), "wi repo archive [NAME]"},
		{strings.Fields("restore project extra"), "wi repo restore [NAME]"},
		{strings.Fields("status project --merge"), "wi repo status [NAME] [--fetch]"},
		{strings.Fields("sync project --reset-to-upstream"), "wi repo sync [NAME] --reset-to-upstream --yes"},
		{strings.Fields("add project --from"), "wi repo add NAME --from SOURCE"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var stderr bytes.Buffer
			// Invalid arguments must fail before any API calls.
			cfg := Config{Stderr: &stderr, API: &apitransport.Clients{}}
			if code := Run(t.Context(), append([]string{"repo"}, tc.args...), cfg); code != ExitUsage {
				t.Fatalf("exit code = %d, stderr: %s", code, &stderr)
			}
			out := stderr.String()
			if strings.Count(out, "Usage:") != 1 || !strings.Contains(out, tc.want) || strings.Contains(out, "[options]") {
				t.Fatalf("want documented usage %q, got:\n%s", tc.want, out)
			}
		})
	}
}
