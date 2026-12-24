package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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
	apitest.BuildFor(t, machine.OS, machine.Arch)
	f := newPlacedFixture(t, "ssh", machine.Config(), profile...)
	f.machine = machine
	return f
}

// newPlacedFixture is a daemon whose placement profile "remote" places items
// with driver.
func newPlacedFixture(t *testing.T, driver string, config map[string]any, profile ...string) *remoteFixture {
	t.Helper()
	f := &remoteFixture{binaryFixture: newBinaryFixture(t)}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		// What the runtime hosts said of their slots.
		_ = filepath.WalkDir(filepath.Join(f.root, "state"), func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.Type().IsRegular() && strings.HasSuffix(path, ".log") {
				if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
					t.Logf("%s:\n%s", path, data[max(len(data)-3000, 0):])
				}
			}
			return nil
		})
	})
	// The slot's commits carry the identity of the daemon's user.
	if err := os.WriteFile(filepath.Join(f.root, "home", ".gitconfig"), []byte("[user]\n\tname = Remote Test\n\temail = remote@example.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if driver != "ssh" {
		apitest.BuildFor(t, "linux", sshtest.Arch(t))
	}
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "remote", "--from", f.source, "--local")
	f.repo = added.Repository.Id
	args := append([]string{"placement", "profile", "add", "remote", "--driver", driver, "--checkout-mode", "clone"}, profile...)
	args = append(args, "--set")
	for key, value := range config {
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
	out, err := f.storeFile(branch, name)
	if err != nil {
		f.t.Fatalf("the store lacks the agent's work: %v %s\n%s", err, out, shown.String())
	}
	return out
}

// storeFile is a file of a branch in the store.
func (f *remoteFixture) storeFile(branch, name string) (string, error) {
	f.t.Helper()
	stores, _ := filepath.Glob(filepath.Join(f.root, "data", "wi", "repositories", f.repo+"*"))
	if len(stores) != 1 {
		f.t.Fatalf("stores: %v", stores)
	}
	out, err := exec.Command("git", "--git-dir", stores[0], "show", branch+":"+name).CombinedOutput()
	return string(out), err
}

// TestCLISSHEndToEnd runs an agent on a machine reached over SSH: it runs a
// turn and edits its clone there, and its work comes back to the store.
func TestCLISSHEndToEnd(t *testing.T) {
	system := "Linux"
	if sshtest.Live(sshtest.MacName) {
		system = "Darwin"
	}
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRemoteFixture(t)
			item := f.start("Remote work", mode, "write file from-agent.txt")
			f.historyReady(item.Id, 2)
			f.idle(item.Id)
			if out := string(f.run("send", item.Id, "--wait", "run command uname -s")); !strings.Contains(out, "output: "+system) {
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

// cutOff asks the item's agent, as another item, for a turn of steps tenths
// of a second that also edits the checkout, and calls cut once it is under
// way. It then checks that the turn arrived whole, as did its notice, once
// each, from the same agent, and that the work comes back to the store.
func (f *remoteFixture) cutOff(item *v1.Item, steps int, cut func()) {
	f.t.Helper()
	var asker v1.CreateAndStartItemResponse
	f.json(&asker, "new", "--repo", f.repo, "--title", "Asker", "--start", "--agent-mode", "headless", "--prompt", "hello")
	f.historyReady(asker.Item.Id, 2)
	f.idle(asker.Item.Id)
	if _, err := f.clients.Items.GrantAccess(f.t.Context(), connect.NewRequest(&v1.GrantAccessRequest{Subject: "item:" + asker.Item.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: item.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})); err != nil {
		f.t.Fatal(err)
	}
	generation := f.agent(item).Generation
	message := fmt.Sprintf("write file cut-off.txt after work for %s", time.Duration(steps)*100*time.Millisecond)
	running, err := f.clients.Workspaces.RunCommand(f.t.Context(), connect.NewRequest(&v1.RunCommandRequest{ItemId: asker.Item.Id, Command: "wi send " + item.Id + " '" + message + "'", TimeoutSeconds: 30}))
	if err != nil {
		f.t.Fatal(err)
	}
	if job := apitest.Wait(f.t, f.clients, running.Msg.Job); job.GetCommand().GetExitCode() != 0 {
		f.t.Fatalf("wi send as the asker: %v", job)
	}
	f.until("the turn", func() bool { return strings.Contains(strings.Join(f.said(item, message), " "), "working 3") })
	cut()
	want := make([]string, 0, steps+1)
	for i := range steps {
		want = append(want, fmt.Sprintf("working %d", i+1))
	}
	f.until("the turn's end", func() bool {
		said := f.said(item, message)
		return len(said) > 0 && strings.HasPrefix(said[len(said)-1], "Echo:")
	})
	said := f.said(item, message)
	if len(said) != steps+1 || !slices.Equal(said[:steps], want) {
		f.t.Fatalf("the turn in the host's history: %q", said)
	}
	f.idle(item.Id)
	if agent := f.agent(item); !agent.Online || agent.Generation != generation || agent.Connection != 0 {
		f.t.Fatalf("after the turn: %v, want the same agent, connected", agent)
	}
	notices := func() (got []string) {
		for _, m := range f.history(asker.Item.Id) {
			if text := historyText(m); m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.Contains(text, "finished its turn") {
				got = append(got, text)
			}
		}
		return got
	}
	f.until("the asker's notice", func() bool { return len(notices()) > 0 })
	f.idle(asker.Item.Id)
	time.Sleep(time.Second)
	if got := notices(); len(got) != 1 || !strings.Contains(got[0], "Echo:") {
		f.t.Fatalf("notices of one turn: %q", got)
	}
	// The agent still takes messages.
	if out := string(f.run("send", item.Id, "--wait", "still there")); !strings.Contains(out, "Echo: still there") {
		f.t.Fatalf("after the loss: %s", out)
	}
	if got := f.exported(item, "cut-off.txt"); got != "written by the agent\n" {
		f.t.Fatalf("exported %q", got)
	}
}

func (f *remoteFixture) agent(item *v1.Item) *v1.Agent {
	f.t.Helper()
	got, err := f.clients.Agents.GetAgent(f.t.Context(), connect.NewRequest(&v1.GetAgentRequest{ItemId: item.Id}))
	if err != nil {
		f.t.Fatal(err)
	}
	return got.Msg.Agent
}

func (f *remoteFixture) history(item string) []*v1.ConversationMessage {
	f.t.Helper()
	var messages []*v1.ConversationMessage
	for before := ""; ; {
		got, err := f.clients.Agents.GetHistory(f.t.Context(), connect.NewRequest(&v1.GetHistoryRequest{ItemId: item, Before: before}))
		if err != nil {
			f.t.Fatal(err)
		}
		messages = append(got.Msg.Messages, messages...)
		if before = got.Msg.NextBefore; before == "" {
			return messages
		}
	}
}

func historyText(m *v1.ConversationMessage) string {
	var b strings.Builder
	for _, part := range m.Parts {
		b.WriteString(part.GetText())
	}
	return b.String()
}

// said is each message of the agent's since the one that holds message.
func (f *remoteFixture) said(item *v1.Item, message string) (said []string) {
	f.t.Helper()
	asked := false
	for _, m := range f.history(item.Id) {
		text := historyText(m)
		if m.Role == v1.MessageRole_MESSAGE_ROLE_USER {
			asked = asked || strings.Contains(text, message)
		} else if asked {
			said = append(said, text)
		}
	}
	return said
}

func (f *remoteFixture) until(what string, done func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(90 * time.Second); !done(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// TestCLISSHKilledConnection resets every connection to the machine during
// a turn, twice: the agent finishes its turn, and all of it arrives once.
func TestCLISSHKilledConnection(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRemoteFixture(t)
			item := f.start("Cut off", mode, "hello")
			f.historyReady(item.Id, 2)
			f.idle(item.Id)
			f.cutOff(item, 60, func() {
				f.machine.Kill()
				time.Sleep(2 * time.Second)
				f.machine.Kill()
			})
		})
	}
}

// TestCLISSHOutage takes the network away during a turn for longer than the
// keepalives tolerate: nothing fails, the agent is reported out of reach,
// and what it did meanwhile arrives once the network is back.
func TestCLISSHOutage(t *testing.T) {
	t.Parallel()
	f := newRemoteFixture(t)
	item := f.start("Outage", "headless", "hello")
	f.historyReady(item.Id, 2)
	f.idle(item.Id)
	f.cutOff(item, 100, func() {
		f.machine.Outage()
		began := time.Now()
		f.until("the outage noticed", func() bool { return f.agent(item).Connection != 0 })
		t.Logf("noticed after %s", time.Since(began).Round(time.Second))
		if agent := f.agent(item); !agent.Online || agent.Status != v1.AgentStatus_AGENT_STATUS_BUSY || !strings.Contains(agent.Reason, "reconnecting") {
			t.Errorf("out of reach: %v", agent)
		}
		if out := string(f.run("agent", "status", item.Id)); !strings.Contains(out, "reconnecting") {
			t.Errorf("wi agent status: %s", out)
		}
		f.until("the slot unreachable", func() bool {
			return f.agent(item).Connection == v1.AgentConnection_AGENT_CONNECTION_UNREACHABLE
		})
		f.machine.Restore()
	})
}

// agentProcesses are the agent drivers running on the machine.
func (f *remoteFixture) agentProcesses() string {
	f.t.Helper()
	if f.machine.OS == "darwin" {
		// This Mac runs the host's side too: only the slots' are in its home.
		var found []string
		for _, line := range strings.Split(f.machine.Processes(f.t, f.machine.Home+"/"), "\n") {
			if strings.Contains(line+" ", "/driver ") {
				found = append(found, line)
			}
		}
		return strings.Join(found, "\n")
	}
	return strings.TrimSpace(f.machine.Run(f.t, `for p in /proc/[0-9]*; do tr '\0' ' ' < $p/cmdline 2>/dev/null; echo; done | grep "[/]driver " || true`))
}

// TestCLISSHOrphan keeps the network away beyond the profile's orphan
// timeout: the machine stops the agent by itself, and the host says so once
// it reaches it.
func TestCLISSHOrphan(t *testing.T) {
	t.Parallel()
	f := newRemoteFixture(t, "--orphan-timeout", "5s")
	item := f.start("Orphan", "headless", "hello")
	f.historyReady(item.Id, 2)
	f.idle(item.Id)
	f.run("send", item.Id, "work for 120s")
	f.until("the turn", func() bool { return strings.Contains(strings.Join(f.said(item, "work for"), " "), "working 3") })
	if f.agentProcesses() == "" {
		t.Fatal("no agent driver runs on the machine")
	}
	f.machine.Outage()
	f.until("the machine stopping the agent", func() bool { return f.agentProcesses() == "" })
	if agent := f.agent(item); !agent.Online {
		t.Fatalf("the host gave up on the machine: %v", agent)
	}
	f.machine.Restore()
	f.until("the agent reported stopped", func() bool { return !f.agent(item).Online })
	f.until("why it stopped", func() bool { return strings.Contains(f.agent(item).Reason, "the slot stopped the agent") })
	if out := string(f.run("agent", "status", item.Id)); !strings.Contains(out, "the slot stopped the agent") {
		t.Fatalf("wi agent status: %s", out)
	}
	if out := string(f.run("send", item.Id, "--wait", "come back")); !strings.Contains(out, "Echo: come back") {
		t.Fatalf("after the orphan timeout: %s", out)
	}
}

// TestCLIDockerKilledConnection kills the docker client that carries the
// connection to a container's slot agent during a turn, twice: as over SSH,
// the turn goes on and arrives once.
func TestCLIDockerKilledConnection(t *testing.T) {
	t.Parallel()
	image := sshtest.Image(t, "docker")
	const prefix = "wi-dockertest-"
	f := newPlacedFixture(t, "docker", map[string]any{"image": image, "user": "box", "cli": sshtest.DockerCLI(t, prefix)})
	var claim *v1.WorkspaceClaim
	item := f.start("Cut off", "headless", "hello")
	f.historyReady(item.Id, 2)
	f.idle(item.Id)
	var shown v1.GetItemResponse
	f.json(&shown, "show", item.Id)
	claim = shown.Item.Checkout.Claim
	kill := func() {
		t.Helper()
		out, err := exec.Command("ps", "-axww", "-o", "pid=,command=").Output()
		if err != nil {
			t.Fatal(err)
		}
		killed := 0
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "internal-slot-agent attach") && strings.Contains(line, "docker") && strings.Contains(line, f.containerID(prefix, claim)) {
				pid, _ := strconv.Atoi(strings.Fields(line)[0])
				if syscall.Kill(pid, syscall.SIGKILL) == nil {
					killed++
				}
			}
		}
		if killed == 0 {
			t.Fatal("no docker client carries the connection")
		}
	}
	f.cutOff(item, 60, func() {
		kill()
		time.Sleep(2 * time.Second)
		kill()
	})
}

func (f *remoteFixture) containerID(prefix string, claim *v1.WorkspaceClaim) string {
	f.t.Helper()
	id := sshtest.Docker(f.t, "ps", "--no-trunc", "--quiet", "--filter", "name="+prefix, "--filter", "label=wi.slot="+claim.GetPlacement().GetSlotId())
	if id == "" {
		f.t.Fatalf("no container of slot %v", claim)
	}
	return id
}
