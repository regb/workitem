// Package wimain is the wi executable's entry point: its command line, and
// the internal-driver commands agent runtimes and drivers run it for.
package wimain

import (
	"context"
	"fmt"
	"os"

	antigravitydriver "github.com/regb/workitem/internal/agentdriver/antigravity"
	claudedriver "github.com/regb/workitem/internal/agentdriver/claude"
	codexdriver "github.com/regb/workitem/internal/agentdriver/codex"
	pidriver "github.com/regb/workitem/internal/agentdriver/pi"
	"github.com/regb/workitem/internal/cli"
	"github.com/regb/workitem/internal/nofollow"
	"github.com/regb/workitem/internal/runtimepath"
	"github.com/regb/workitem/internal/slotagent"
	"github.com/regb/workitem/internal/slotfiles"
)

func runtimeCheck(logPath string) error {
	log, err := nofollow.OpenLog(logPath)
	if err != nil {
		return fmt.Errorf("runtime check: open runtime log: %w", err)
	}
	defer log.Close()
	_, err = log.WriteString(runtimepath.CheckLine + "\n")
	return err
}

// Run runs wi with args, its command line without the program name, and
// returns its exit status. A test binary that stands in for the wi
// executable runs it too.
func Run(ctx context.Context, args []string) int {
	if len(args) > 0 && args[0] == "internal-driver" {
		if len(args) == 4 && args[1] == "claude" && args[2] == "hook" {
			if err := claudedriver.RunHook(ctx, args[3], os.Stdin); err != nil {
				os.Stderr.WriteString(err.Error() + "\n")
				return 1
			}
			return 0
		}
		if len(args) == 4 && args[1] == "claude" && args[2] == "ask" {
			// Never fails the tool call: without an answer, Claude shows its
			// own dialog.
			claudedriver.RunAskHook(ctx, args[3], os.Stdin, os.Stdout)
			return 0
		}
		var run func(context.Context) error
		if len(args) == 2 {
			switch args[1] {
			case "pi":
				run = pidriver.Run
			case "claude":
				run = claudedriver.Run
			case "antigravity":
				run = antigravitydriver.Run
			case "codex":
				run = codexdriver.Run
			}
		}
		if run == nil {
			os.Stderr.WriteString("usage: wi internal-driver <pi|claude|antigravity|codex>\n")
			return 2
		}
		if err := run(ctx); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			return 1
		}
		return 0
	}
	// The placement doctor's stand-in for a TUI agent's driver: in a
	// terminal, it opens a runtime log the way drivers do.
	if len(args) == 2 && args[0] == runtimepath.CheckCommand {
		if err := runtimeCheck(args[1]); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			return 1
		}
		return 0
	}
	// The file helper of a slot whose checkout is not on the daemon's host.
	if len(args) > 0 && args[0] == slotfiles.Command {
		return slotfiles.Main(ctx, args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	// wi's presence in a slot reached through its driver's exec.
	if len(args) > 0 && args[0] == slotagent.Command {
		return slotagent.Main(ctx, args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	return cli.Main(ctx, args)
}
