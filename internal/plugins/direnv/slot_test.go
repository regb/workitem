package direnv

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/plugin"
)

// fakeDirenv runs a command with the .envrc of the current directory
// sourced, as direnv does.
const fakeDirenv = `#!/bin/sh
case $1 in
allow) echo allowed >&2 ;;
exec) shift 2; . ./.envrc || exit 1; export DIRENV_DIFF=state; exec "$@" ;;
esac
`

// slotRequest is a request whose Exec runs in a checkout with this .envrc,
// with direnv on PATH or not.
func slotRequest(t *testing.T, envrc string, direnv bool, runs *int) plugin.EnvironmentRequest {
	t.Helper()
	checkout, bin := t.TempDir(), t.TempDir()
	if envrc != "" {
		if err := os.WriteFile(filepath.Join(checkout, ".envrc"), []byte(envrc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"env", "cat"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if direnv {
		if err := os.WriteFile(filepath.Join(bin, "direnv"), []byte(fakeDirenv), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return plugin.EnvironmentRequest{Values: map[string]string{"PLACED": "by-profile"}, Exec: func(ctx context.Context, req contract.ExecRequest) (int, error) {
		*runs++
		if strings.Join(req.Explicit, ",") != "PLACED" {
			t.Errorf("explicit variables: %v", req.Explicit)
		}
		cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
		cmd.Dir, cmd.Env = checkout, append([]string{"PATH=" + bin, "KEPT=same"}, req.Environment...)
		cmd.Stdout, cmd.Stderr = req.Stdout, req.Stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), nil
		}
		return 0, err
	}}
}

func TestEnvrcOfASlotIsLoadedInIt(t *testing.T) {
	p := plugin.Pipeline{Hooks: []plugin.Hooks{New(&lifecycleClient{})}}
	load := func(request plugin.EnvironmentRequest) (map[string]string, error) {
		values, _, _, err := p.Environment(context.Background(), "runtime", request)
		return values, err
	}
	runs := 0
	values, err := load(slotRequest(t, "export TOOL=\"for $PLACED\"\nexport MANY='a\nb=c'\nPATH=\"$PWD/bin:$PATH\"\n", true, &runs))
	if err != nil {
		t.Fatal(err)
	}
	if values["TOOL"] != "for by-profile" || values["MANY"] != "a\nb=c" || !strings.Contains(values["PATH"], "/bin:") {
		t.Fatalf("loaded: %v", values)
	}
	for _, name := range []string{"KEPT", "DIRENV_DIFF", "PWD", "SHLVL", "_"} {
		if value, ok := values[name]; ok {
			t.Errorf("%s=%q is no change of the .envrc", name, value)
		}
	}
	if values, err := load(slotRequest(t, "", true, &runs)); err != nil || len(values) != 1 {
		t.Fatalf("no .envrc: %v %v", values, err)
	}
	if _, err := load(slotRequest(t, "export A=b", false, &runs)); err == nil || !strings.Contains(err.Error(), "no direnv") {
		t.Fatalf("no direnv: %v", err)
	}
	if _, err := load(slotRequest(t, "echo the flake is broken >&2; return 1", true, &runs)); err == nil || !strings.Contains(err.Error(), "the flake is broken") {
		t.Fatalf("failing .envrc: %v", err)
	}
	runs = 0
	p.Options = func(context.Context, string, string) (map[string]any, error) {
		return map[string]any{"load": false}, nil
	}
	if _, err := load(slotRequest(t, "export A=b", true, &runs)); err != nil || runs != 0 {
		t.Fatalf("loading off: %d runs, %v", runs, err)
	}
}
