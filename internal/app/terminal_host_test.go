package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	tmuxpkg "github.com/regb/workitem/internal/tmux"
)

type hostTerminalRunner struct {
	exists bool
	calls  [][]string
}

func (r *hostTerminalRunner) Run(_ context.Context, _ string, args, _ []string) ([]byte, error) {
	r.calls = append(r.calls, append([]string(nil), args...))
	if args[0] == "has-session" && !r.exists {
		return nil, errors.New("exit status 1")
	}
	return nil, nil
}

func TestHostSlotSessionKeepsTmuxShellSettings(t *testing.T) {
	a, _, m := newCoreTestApp(t, time.Now(), model.StateActive, false)
	spec := a.terminalService().Spec(m, nil, nil)
	if spec.CWD != m.Checkout.Claim.Path || len(spec.ShellCommand) != 0 {
		t.Fatalf("host terminal must use slot cwd without a shell helper: %+v", spec)
	}
	for _, exists := range []bool{false, true} {
		runner := &hostTerminalRunner{exists: exists}
		if _, err := (tmuxpkg.Client{Runner: runner}).EnsureSession(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		for _, args := range runner.calls {
			for _, arg := range args {
				if strings.Contains(arg, "default-command") || strings.Contains(arg, "default-shell") || strings.Contains(arg, "internal-slot-shell") {
					t.Fatalf("host session changed or wrapped tmux shell settings: %v", args)
				}
			}
		}
	}
}
