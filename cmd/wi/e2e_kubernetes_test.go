package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/slotdrivers/kubernetes/kubetest"
)

// clusterFixture is a daemon whose placement profile "remote" places items
// in pods of a namespace of the test's own.
type clusterFixture struct {
	*remoteFixture
	cluster   *kubetest.Cluster
	namespace string
}

func newClusterFixture(t *testing.T) *clusterFixture {
	t.Helper()
	t.Parallel()
	cluster := kubetest.Start(t)
	namespace := cluster.Namespace(t)
	return &clusterFixture{newPlacedFixture(t, "kubernetes", cluster.Config(namespace)), cluster, namespace}
}

// begun is an item whose agent finished its first turn in its pod.
func (f *clusterFixture) begun(title, mode string) *v1.Item {
	f.t.Helper()
	item := f.start(title, mode, "hello")
	f.historyReady(item.Id, 2)
	f.idle(item.Id)
	if pods := f.pods(); len(pods) != 1 {
		f.t.Fatalf("pods of one item: %v", pods)
	}
	return item
}

func (f *clusterFixture) pods() []string {
	f.t.Helper()
	return f.cluster.Pods(f.t, f.namespace)
}

// emptied waits until the released slots' pods are gone.
func (f *clusterFixture) emptied() {
	f.t.Helper()
	f.until("no pod left", func() bool { return len(f.pods()) == 0 })
}

// TestCLIKubernetesEndToEnd runs an agent in a pod: it edits its clone
// there, its work comes back to the store, and the pod goes with the claim.
func TestCLIKubernetesEndToEnd(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			f := newClusterFixture(t)
			item := f.begun("In a pod", mode)
			f.run("send", item.Id, "--wait", "write file from-agent.txt")
			if out := string(f.run("send", item.Id, "--wait", "run command uname -s")); !strings.Contains(out, "output: Linux") {
				t.Fatalf("the agent does not run in the pod: %s", out)
			}
			if out := string(f.run("send", item.Id, "--wait", "run command wi show --json")); !strings.Contains(out, item.Id) || !strings.Contains(out, "status: 0") {
				t.Fatalf("wi in the pod: %s", out)
			}
			if got := f.exported(item, "from-agent.txt"); got != "written by the agent\n" {
				t.Fatalf("exported %q", got)
			}
			f.emptied()
		})
	}
}

// TestCLIKubernetesKilledConnection resets every connection to the cluster
// during a turn, twice.
func TestCLIKubernetesKilledConnection(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			f := newClusterFixture(t)
			item := f.begun("Cut off", mode)
			f.cutOff(item, 60, func() {
				f.cluster.Kill()
				time.Sleep(2 * time.Second)
				f.cluster.Kill()
			})
			f.emptied()
		})
	}
}

// TestCLIKubernetesOutage takes the cluster out of reach during a turn: the
// slot is never taken for lost, and the turn arrives once it is back.
func TestCLIKubernetesOutage(t *testing.T) {
	f := newClusterFixture(t)
	item := f.begun("Outage", "headless")
	f.cutOff(item, 100, func() {
		f.cluster.Outage()
		f.until("the outage noticed", func() bool { return f.agent(item).Connection != 0 })
		f.until("the slot unreachable", func() bool {
			return f.agent(item).Connection == v1.AgentConnection_AGENT_CONNECTION_UNREACHABLE
		})
		if agent := f.agent(item); !agent.Online || agent.Status != v1.AgentStatus_AGENT_STATUS_BUSY {
			t.Errorf("out of reach: %v", agent)
		}
		f.cluster.Restore()
	})
	f.emptied()
}

// TestCLIKubernetesDaemonRestart restarts the daemon during a turn, twice.
func TestCLIKubernetesDaemonRestart(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			f := newClusterFixture(t)
			item := f.begun("Restarted", mode)
			f.restartDuringTurn(item)
			f.emptied()
		})
	}
}

// TestCLIKubernetesEviction evicts the pod of an item during a turn: the
// item says so, and its agent starts again in a new pod, with its
// conversation and what its branch had.
func TestCLIKubernetesEviction(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) {
			f := newClusterFixture(t)
			item := f.begun("Evicted", mode)
			f.run("send", item.Id, "--wait", "write file kept.txt")
			committed, err := f.clients.Workspaces.RunCommand(t.Context(), connect.NewRequest(&v1.RunCommandRequest{ItemId: item.Id, Command: "git add -A && git commit -qm kept", TimeoutSeconds: 30}))
			if err != nil {
				t.Fatal(err)
			}
			if job := apitest.Wait(t, f.clients, committed.Msg.Job); job.GetCommand().GetExitCode() != 0 {
				t.Fatalf("commit in the pod: %v", job)
			}
			// The end of a turn exports the clone.
			f.run("send", item.Id, "--wait", "remember me")
			f.until("the export", func() bool {
				var shown v1.GetItemResponse
				f.json(&shown, "show", item.Id)
				_, err := f.storeFile(shown.Item.Checkout.Branch, "kept.txt")
				return err == nil && !shown.GetObservation().GetCapturing()
			})
			first := f.pods()[0]
			f.run("send", item.Id, "work for 120s")
			f.until("the turn", func() bool { return strings.Contains(strings.Join(f.said(item, "work for"), " "), "working 3") })
			f.cluster.Evict(t, f.namespace, first)
			f.until("the agent reported stopped", func() bool { return !f.agent(item).Online })
			if reason := f.agent(item).Reason; !strings.Contains(reason, "the slot is gone: pod "+first) {
				t.Errorf("why it stopped: %q", reason)
			}
			if out := string(f.run("agent", "status", item.Id)); !strings.Contains(out, "the slot is gone") {
				t.Errorf("wi agent status: %s", out)
			}
			if out := string(f.run("send", item.Id, "--wait", "come back")); !strings.Contains(out, "Echo:") {
				t.Fatalf("after the eviction: %s", out)
			}
			f.idle(item.Id)
			if out := string(f.run("send", item.Id, "--wait", "run command cat kept.txt")); !strings.Contains(out, "written by the agent") {
				t.Fatalf("the new pod's checkout: %s", out)
			}
			if pods := f.pods(); len(pods) != 1 || pods[0] == first {
				t.Fatalf("pods after %s: %v", first, pods)
			}
			var said []string
			for _, m := range f.history(item.Id) {
				if m.Role == v1.MessageRole_MESSAGE_ROLE_USER {
					said = append(said, historyText(m))
				}
			}
			history := strings.Join(said, "\n")
			if !strings.Contains(history, "remember me") || strings.Count(history, fmt.Sprintf("slot %s was lost", strings.TrimPrefix(first, "wi-"))) != 1 {
				t.Fatalf("the conversation: %s", history)
			}
			f.run("agent", "runtime", "stop", "--item", item.Id, "--force")
			f.run("close", item.Id, "--resolution", "completed")
			f.emptied()
		})
	}
}
