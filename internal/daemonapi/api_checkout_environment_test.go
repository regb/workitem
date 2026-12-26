package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/slotdrivers/sandbox"
)

// withDirenv puts a direnv first on the daemon's PATH that sources the
// .envrc it finds.
func withDirenv(t *testing.T) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const direnv = "#!/bin/sh\ncase $1 in\nallow) ;;\nexec) shift 2; . ./.envrc || exit 1; exec \"$@\" ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "direnv"), []byte(direnv), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// checkSlotEnvrc checks that commands, setup and the agent of a slot that
// encloses its processes get its checkout's .envrc, evaluated there, under
// what wi sets.
func checkSlotEnvrc(t *testing.T, f sandboxFixture, item, slots string) {
	t.Helper()
	f.run(t, item, `printf 'export FROM_ENVRC="$PLACED in $PWD"\nexport PLACED=by-envrc\nPATH="$PWD/tools:$PATH"\n' > .envrc && mkdir -p tools && printf 'echo from the checkout\n' > tools/checkout-tool && chmod +x tools/checkout-tool`)
	check := func(how, env string) {
		t.Helper()
		if !strings.Contains(env, "FROM_ENVRC=by-profile in "+slots) || !strings.Contains(env, "PLACED=by-profile") || strings.Contains(env, "PLACED=by-envrc") {
			t.Fatalf("%s: the .envrc's variables:\n%s", how, env)
		}
	}
	check("command", f.run(t, item, "env"))
	if out := f.run(t, item, "command -v checkout-tool"); !strings.Contains(out, "/tools/checkout-tool") {
		t.Fatalf("the .envrc's PATH: %s", out)
	}
	startAgent(t, f.Fixture, item)
	f.prompt(t, item, "run command env")
	check("agent", lastAnswer(t, f.Fixture, item))

	// One that fails does not keep work from running, and says why.
	f.run(t, item, `printf 'echo no nix here >&2\nreturn 1\n' > .envrc`)
	if out := f.run(t, item, "echo ran"); !strings.Contains(out, "\nran") || !strings.Contains(out, "without the checkout's own environment") || !strings.Contains(out, "no nix here") {
		t.Fatalf("a failing .envrc: %s", out)
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item, Force: true})
	setup := apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.SetupWorkspace, &v1.SetupWorkspaceRequest{ItemId: item}).Job)
	if setup.State != v1.JobState_JOB_STATE_SUCCEEDED || !strings.Contains(setup.String(), "no nix here") {
		t.Fatalf("setup with a failing .envrc: %v", setup)
	}
	startAgent(t, f.Fixture, item)
}

func TestSandboxedItemLoadsItsEnvrc(t *testing.T) {
	withDirenv(t)
	f := newSandboxFixture(t, "envrc", sandbox.NetworkNone)
	item, _ := f.start(t, "with an envrc")
	checkSlotEnvrc(t, f, item.Id, f.slots)
	// What the sandbox refuses is explained, with what to do.
	if out := f.run(t, item.Id, "echo x > /etc/wi-sandbox-refusal"); !strings.Contains(out, "wi move --place local --item "+item.Id) || strings.Contains(out, "Run as me") {
		t.Fatalf("a refusal: %s", out)
	}
	if out := f.run(t, item.Id, "exit 3"); strings.Contains(out, "sandbox") || strings.Contains(out, "Run as me") {
		t.Fatalf("an ordinary failure: %s", out)
	}
}

func TestRelayedItemLoadsItsEnvrc(t *testing.T) {
	withDirenv(t)
	f := newRelayedFixture(t, "envrc")
	checkSlotEnvrc(t, f.sandboxFixture, f.start(t, "with an envrc").Id, f.slots)
}
