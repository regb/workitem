package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
)

// remoteFixture is a daemon whose placement profile "remote" places items on
// a machine reached over SSH.
type remoteFixture struct {
	*binaryFixture
	machine *sshtest.Machine
	repo    string
}

func newRemoteFixture(t *testing.T, profile ...string) *remoteFixture {
	t.Helper()
	machine := sshtest.Start(t)
	f := &remoteFixture{binaryFixture: newBinaryFixture(t), machine: machine}
	// The slot's commits carry the identity of the daemon's user.
	if err := os.WriteFile(filepath.Join(f.root, "home", ".gitconfig"), []byte("[user]\n\tname = Remote Test\n\temail = remote@example.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	apitest.BuildFor(t, "linux", sshtest.Arch(t))
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "remote", "--from", f.source, "--local")
	f.repo = added.Repository.Id
	args := append([]string{"placement", "profile", "add", "remote", "--driver", "ssh", "--checkout-mode", "clone"}, profile...)
	args = append(args, "--set")
	for key, value := range machine.Config() {
		args = append(args, fmt.Sprintf("%s=%v", key, value))
	}
	f.run(args...)
	return f
}

// start starts an agent on the machine with a first prompt.
func (f *remoteFixture) start(title, mode, prompt string) *v1.Item {
	f.t.Helper()
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", f.repo, "--title", title, "--place", "remote", "--start", "--agent-mode", mode, "--prompt", prompt)
	return started.Item
}

// exported closes the item as completed and returns a file of its branch in
// the store: what the agent wrote on the machine came back.
func (f *remoteFixture) exported(item *v1.Item, name string) string {
	f.t.Helper()
	var shown v1.GetItemResponse
	f.json(&shown, "show", item.Id)
	branch := shown.Item.Checkout.Branch
	running, err := f.clients.Workspaces.RunCommand(f.t.Context(), connect.NewRequest(&v1.RunCommandRequest{ItemId: item.Id, Command: "git add -A && git commit -m 'by the agent'", TimeoutSeconds: 30}))
	if err != nil {
		f.t.Fatal(err)
	}
	if job := apitest.Wait(f.t, f.clients, running.Msg.Job); job.GetCommand().GetExitCode() != 0 {
		f.t.Fatalf("commit on the machine: %v", job)
	}
	f.run("agent", "runtime", "stop", "--item", item.Id, "--force")
	f.run("close", item.Id, "--resolution", "completed")
	stores, _ := filepath.Glob(filepath.Join(f.root, "data", "wi", "repositories", f.repo+"*"))
	if len(stores) != 1 {
		f.t.Fatalf("stores: %v", stores)
	}
	out, err := exec.Command("git", "--git-dir", stores[0], "show", branch+":"+name).CombinedOutput()
	if err != nil {
		f.t.Fatalf("the store lacks the agent's work: %v %s\n%s", err, out, shown.String())
	}
	return string(out)
}

// TestCLISSHEndToEnd runs an agent on a machine reached over SSH: it runs a
// turn and edits its clone there, and its work comes back to the store.
func TestCLISSHEndToEnd(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRemoteFixture(t)
			item := f.start("Remote work", mode, "write file from-agent.txt")
			f.historyReady(item.Id, 2)
			f.idle(item.Id)
			if out := string(f.run("send", item.Id, "--wait", "run command uname -s")); !strings.Contains(out, "output: Linux") {
				t.Fatalf("the agent does not run on the machine: %s", out)
			}
			if out := string(f.run("send", item.Id, "--wait", "run command wi show --json")); !strings.Contains(out, item.Id) || !strings.Contains(out, "status: 0") {
				t.Fatalf("wi on the machine: %s", out)
			}
			if got := f.exported(item, "from-agent.txt"); got != "written by the agent\n" {
				t.Fatalf("exported %q", got)
			}
		})
	}
}
