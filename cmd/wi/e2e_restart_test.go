package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
)

// restartDaemon stops the daemon and starts it again, as a deploy does,
// with away between the two. The runtime hosts, each a process of its own,
// stay.
func (f *remoteFixture) restartDaemon(away func()) {
	f.t.Helper()
	f.run("daemon", "stop")
	if away != nil {
		away()
	}
	f.run("daemon", "start")
}

// deploy installs another build of wi while an agent runs, as
// scripts/install-local --shared does: the daemon is stopped with the old
// build, and started again with the new one. The runtime hosts stay of the
// old. A build's identity includes its file's time, so a copy is another
// build.
func (f *remoteFixture) deploy(away func()) {
	f.t.Helper()
	f.run("daemon", "stop")
	if away != nil {
		away()
	}
	dir := filepath.Join(f.root, "deployed")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	built, _ := filepath.Glob(f.wi + "*")
	for _, from := range built {
		to := filepath.Join(dir, filepath.Base(from))
		in, err := os.Open(from)
		if err != nil {
			f.t.Fatal(err)
		}
		out, err := os.OpenFile(to+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err == nil {
			_, err = io.Copy(out, in)
			_ = out.Close()
		}
		_ = in.Close()
		if err == nil {
			err = os.Rename(to+".new", to)
		}
		if err != nil {
			f.t.Fatal(err)
		}
	}
	f.wi = filepath.Join(dir, filepath.Base(f.wi))
	f.run("daemon", "start")
}

// working checks that the item's agent is reported as in the middle of its
// turn, by the API and by wi agent status, with the given connection.
func (f *remoteFixture) working(item *v1.Item, connection v1.AgentConnection) {
	f.t.Helper()
	agent := f.agent(item)
	if !agent.Online || agent.Status != v1.AgentStatus_AGENT_STATUS_BUSY || agent.Connection != connection {
		f.t.Errorf("during the turn: %v, want busy with connection %v", agent, connection)
	}
	out := string(f.run("agent", "status", item.Id))
	if !strings.Contains(out, "busy") || strings.Contains(out, "reconnecting") != (connection == v1.AgentConnection_AGENT_CONNECTION_RECONNECTING) {
		f.t.Errorf("wi agent status during the turn, connection %v: %s", connection, out)
	}
}

// restartDuringTurn restarts the daemon during a turn, twice: once at once,
// and once leaving it down for a while.
func (f *remoteFixture) restartDuringTurn(item *v1.Item) {
	f.t.Helper()
	f.cutOff(item, 120, func() {
		f.working(item, 0)
		f.restartDaemon(nil)
		f.working(item, 0)
		f.restartDaemon(func() { time.Sleep(4 * time.Second) })
		f.working(item, 0)
	})
}

// TestCLISSHDaemonRestart restarts the daemon while an agent on a remote
// machine is in the middle of a turn: the turn goes on, and all of it
// arrives once.
func TestCLISSHDaemonRestart(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRemoteFixture(t)
			item := f.start("Restarted", mode, "hello")
			f.historyReady(item.Id, 2)
			f.idle(item.Id)
			f.restartDuringTurn(item)
		})
	}
}

// TestCLIDockerDaemonRestart is the same in a container.
func TestCLIDockerDaemonRestart(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			image := sshtest.Image(t, "docker")
			f := newPlacedFixture(t, "docker", map[string]any{"image": image, "user": "box", "cli": sshtest.DockerCLI(t, "wi-dockertest-")})
			item := f.start("Restarted", mode, "hello")
			f.historyReady(item.Id, 2)
			f.idle(item.Id)
			f.restartDuringTurn(item)
		})
	}
}

// TestCLISSHDaemonRestartDuringOutage restarts the daemon while the machine
// is out of reach, and brings the network back later: the new daemon says
// that the slot is out of reach, and what the agent did meanwhile arrives.
func TestCLISSHDaemonRestartDuringOutage(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRemoteFixture(t)
			item := f.start("Restarted", mode, "hello")
			f.historyReady(item.Id, 2)
			f.idle(item.Id)
			f.cutOff(item, 100, func() {
				f.machine.Outage()
				f.until("the outage noticed", func() bool { return f.agent(item).Connection != 0 })
				f.restartDaemon(nil)
				f.working(item, v1.AgentConnection_AGENT_CONNECTION_RECONNECTING)
				f.until("the slot unreachable", func() bool {
					return f.agent(item).Connection == v1.AgentConnection_AGENT_CONNECTION_UNREACHABLE
				})
				f.machine.Restore()
			})
		})
	}
}

// TestCLISSHOutageWhileDaemonDown loses the machine and gets it back while
// no daemon runs, and the turn ends then too.
func TestCLISSHOutageWhileDaemonDown(t *testing.T) {
	t.Parallel()
	f := newRemoteFixture(t)
	item := f.start("Restarted", "headless", "hello")
	f.historyReady(item.Id, 2)
	f.idle(item.Id)
	f.cutOff(item, 60, func() {
		f.restartDaemon(func() {
			f.machine.Kill()
			f.machine.Outage()
			time.Sleep(8 * time.Second)
			f.machine.Restore()
		})
	})
}

// TestCLISSHDeploy updates wi while the machine is out of reach: the new
// daemon takes what an agent's host of the old build says of its
// connection, and at last of its end.
func TestCLISSHDeploy(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRemoteFixture(t, "--orphan-timeout", "50s")
			item := f.start("Deployed", mode, "hello")
			f.historyReady(item.Id, 2)
			f.idle(item.Id)
			f.cutOff(item, 150, func() {
				f.machine.Outage()
				f.until("the outage noticed", func() bool { return f.agent(item).Connection != 0 })
				f.deploy(nil)
				f.working(item, v1.AgentConnection_AGENT_CONNECTION_RECONNECTING)
				f.machine.Restore()
				f.until("the connection restored", func() bool { return f.agent(item).Connection == 0 })
			})
		})
	}
}

// TestCLISSHDeployBeforeOrphan updates wi before the machine stops the agent
// by itself: the new daemon still learns why it stopped.
func TestCLISSHDeployBeforeOrphan(t *testing.T) {
	t.Parallel()
	f := newRemoteFixture(t, "--orphan-timeout", "5s")
	item := f.start("Orphan", "headless", "hello")
	f.historyReady(item.Id, 2)
	f.idle(item.Id)
	f.run("send", item.Id, "work for 120s")
	f.until("the turn", func() bool { return strings.Contains(strings.Join(f.said(item, "work for"), " "), "working 3") })
	f.deploy(nil)
	f.machine.Outage()
	f.until("the machine stopping the agent", func() bool { return f.agentProcesses() == "" })
	f.machine.Restore()
	f.until("the agent reported stopped", func() bool { return !f.agent(item).Online })
	f.until("why it stopped", func() bool { return strings.Contains(f.agent(item).Reason, "the slot stopped the agent") })
	if out := string(f.run("send", item.Id, "--wait", "come back")); !strings.Contains(out, "Echo: come back") {
		t.Fatalf("after the deploy and the orphan timeout: %s", out)
	}
}

// TestCLISSHWiDuringRestart has the agent run wi on the machine while the
// daemon is stopped: the command waits for the daemon.
func TestCLISSHWiDuringRestart(t *testing.T) {
	t.Parallel()
	f := newRemoteFixture(t)
	item := f.start("Calls", "headless", "hello")
	f.historyReady(item.Id, 2)
	f.idle(item.Id)
	const message = "work for 2s run command wi show --json"
	f.run("send", item.Id, message)
	f.until("the turn", func() bool { return strings.Contains(strings.Join(f.said(item, message), " "), "working 3") })
	f.restartDaemon(func() { time.Sleep(6 * time.Second) })
	f.until("the turn's end", func() bool {
		said := f.said(item, message)
		return len(said) > 0 && strings.HasPrefix(said[len(said)-1], "Echo:")
	})
	said := f.said(item, message)
	if answer := said[len(said)-1]; !strings.Contains(answer, "status: 0") || !strings.Contains(answer, item.Id) {
		t.Fatalf("wi while the daemon was stopped: %s", answer)
	}
}

// TestCLISSHRestartBeforeExport starts a daemon on the state of one that was
// stopped once a turn ended but before its work was exported: it exports it
// by itself.
func TestCLISSHRestartBeforeExport(t *testing.T) {
	t.Parallel()
	f := newRemoteFixture(t)
	item := f.start("Settled", "headless", "hello")
	f.historyReady(item.Id, 2)
	f.idle(item.Id)
	stores, _ := filepath.Glob(filepath.Join(f.root, "data", "wi", "repositories", f.repo+"*"))
	if len(stores) != 1 {
		t.Fatalf("stores: %v", stores)
	}
	git := func(args ...string) (string, error) {
		out, err := exec.Command("git", append([]string{"--git-dir", stores[0]}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	snapshot := func() (ref, commit string) {
		out, _ := git("for-each-ref", "--format=%(refname) %(objectname)", "refs/wi/slot/"+item.Id)
		for _, line := range strings.Split(out, "\n") {
			if name, sha, ok := strings.Cut(line, " "); ok && strings.HasSuffix(name, "/snapshot") {
				return name, sha
			}
		}
		return "", ""
	}
	exported := func() bool {
		_, commit := snapshot()
		_, err := git("cat-file", "-e", commit+":settled.txt")
		return commit != "" && err == nil
	}
	f.until("the first turn's export", func() bool { _, commit := snapshot(); return commit != "" })
	_, before := snapshot()
	// Exports are told apart by the second.
	time.Sleep(1100 * time.Millisecond)
	f.run("send", item.Id, "--wait", "write file settled.txt")
	f.until("the turn's export", exported)
	f.run("daemon", "stop")
	ref, _ := snapshot()
	if _, err := git("update-ref", ref, before); err != nil || exported() {
		t.Fatalf("take the export back: %v", err)
	}
	f.run("daemon", "start")
	f.until("the export by the new daemon", exported)
}
