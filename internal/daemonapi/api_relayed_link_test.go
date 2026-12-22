package daemonapi_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// relays are the processes that carry the host's connection to the slot
// agents of the fixture's slots.
func (f relayedFixture) relays(t *testing.T) []int {
	t.Helper()
	return f.processes(t, " attach ")
}

func (f relayedFixture) processes(t *testing.T, kind string) []int {
	t.Helper()
	out, err := exec.Command("ps", "-axww", "-o", "pid=,command=").Output()
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "internal-slot-agent"+kind) && strings.Contains(line, "--dir "+f.slots) {
			pid, _ := strconv.Atoi(strings.Fields(line)[0])
			pids = append(pids, pid)
		}
	}
	return pids
}

// cut kills the connection to the slot.
func (f relayedFixture) cut(t *testing.T) {
	t.Helper()
	pids := f.relays(t)
	if len(pids) == 0 {
		t.Fatal("nothing carries the connection to the slot")
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// onceEach checks that a turn of "work for" reached the host's history
// whole: every step once, in order, then the answer.
func onceEach(t *testing.T, f *apitest.Fixture, item, message string, steps int) {
	t.Helper()
	var got []string
	started := false
	for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item}).Messages {
		text := messageText(m)
		if m.Role == v1.MessageRole_MESSAGE_ROLE_USER {
			started = started || strings.Contains(text, message)
			continue
		}
		if started {
			got = append(got, strings.Fields(text)...)
		}
	}
	var want []string
	for i := range steps {
		want = append(want, "working", strconv.Itoa(i+1))
	}
	joined, prefix := strings.Join(got, " "), strings.Join(want, " ")+" Echo:"
	if !strings.HasPrefix(joined, prefix) || strings.Count(joined, "Echo:") != 1 {
		t.Fatalf("the turn in history:\n%s\nwant %s once", joined, prefix)
	}
}

// TestRelayedAgentSurvivesLostConnections kills the exec that carries the
// connection to the slot, again and again during a turn: the agent works
// on, and its conversation and its turn's notice arrive once.
func TestRelayedAgentSurvivesLostConnections(t *testing.T) {
	t.Parallel()
	f := newRelayedFixture(t, "killed")
	asker, _ := activeItem(t, f.Fixture, f.repo, "Asker")
	startAgent(t, f.Fixture, asker.Id)
	item := f.start(t, "Cut off")
	startAgent(t, f.Fixture, item.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + asker.Id, Target: itemAccessTarget(item.Id), Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	generation := call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent.Generation
	accessSend(t, accessRuntimeClients(t, f.Fixture, asker.Id), &v1.SendMessageRequest{ItemId: item.Id, Text: "work for 4s"})
	eventually(t, "the turn", func() bool {
		return call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent.Status == v1.AgentStatus_AGENT_STATUS_BUSY
	})
	for range 3 {
		f.cut(t)
		time.Sleep(time.Second)
	}
	apitest.WaitIdle(t, f.Clients, item.Id)
	onceEach(t, f.Fixture, item.Id, "work for 4s", 40)
	agent := call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent
	if !agent.Online || agent.Generation != generation || agent.Connection != 0 {
		t.Fatalf("after the turn: %v, want the same agent, connected", agent)
	}
	notices := func() []string {
		var got []string
		for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: asker.Id}).Messages {
			if text := messageText(m); m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.HasPrefix(text, "wi notice:") && strings.Contains(text, "finished its turn") {
				got = append(got, text)
			}
		}
		return got
	}
	eventually(t, "the asker's notice", func() bool { return len(notices()) > 0 })
	time.Sleep(time.Second)
	if got := notices(); len(got) != 1 {
		t.Fatalf("notices of one turn: %q", got)
	}
}

// block makes the slot out of reach: the driver's execs fail while the
// returned restore was not called.
func (f relayedFixture) block(t *testing.T) (restore func()) {
	t.Helper()
	file := filepath.Join(f.slots, apitest.DirectoryUnreachable)
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.cut(t)
	return func() { _ = os.Remove(file) }
}

// TestRelayedAgentOutOfReach keeps a slot out of reach during a turn: the
// agent is reported as such rather than failed, messages to it are refused,
// and what it did meanwhile arrives once it is reached again.
func TestRelayedAgentOutOfReach(t *testing.T) {
	t.Parallel()
	f := newRelayedFixture(t, "outage")
	item := f.start(t, "Out of reach")
	startAgent(t, f.Fixture, item.Id)
	call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item.Id, Text: "work for 3s"})
	agent := func() *v1.Agent {
		return call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent
	}
	eventually(t, "the turn", func() bool { return agent().Status == v1.AgentStatus_AGENT_STATUS_BUSY })
	restore := f.block(t)
	defer restore()
	eventually(t, "the lost connection", func() bool { return agent().Connection == v1.AgentConnection_AGENT_CONNECTION_RECONNECTING })
	time.Sleep(4 * time.Second)
	if a := agent(); !a.Online || a.Status != v1.AgentStatus_AGENT_STATUS_BUSY || a.ConnectionLostAt == nil || !strings.Contains(a.Reason, "reconnecting") {
		t.Fatalf("out of reach: %v", a)
	}
	eventually(t, "the item's observation", func() bool {
		return agentsItem(t, f.Fixture, item.Id).Observation.GetAgentConnection() == v1.AgentConnection_AGENT_CONNECTION_RECONNECTING
	})
	_, err := f.Clients.Agents.SendMessage(t.Context(), connect.NewRequest(&v1.SendMessageRequest{ItemId: item.Id, Text: "too soon"}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "reconnecting") {
		t.Fatalf("a message to an agent out of reach: %v", err)
	}
	restore()
	eventually(t, "the connection", func() bool { return agent().Connection == 0 })
	apitest.WaitIdle(t, f.Clients, item.Id)
	onceEach(t, f.Fixture, item.Id, "work for 3s", 30)
	f.prompt(t, item.Id, "again")
	if answer := lastAnswer(t, f.Fixture, item.Id); answer != "Echo: again" {
		t.Fatalf("after the outage: %q", answer)
	}

	// Stopping does not wait for a slot out of reach.
	defer f.block(t)()
	eventually(t, "the lost connection", func() bool { return agent().Connection != 0 })
	started := time.Now()
	stopped := call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id, Force: true})
	eventually(t, "the agent stopped", func() bool { return !agent().Online })
	if took := time.Since(started); took > 15*time.Second {
		t.Fatalf("stopping took %s", took)
	}
	if !strings.Contains(fmt.Sprint(stopped), "out of reach") {
		t.Fatalf("stopping said nothing of the slot: %v", stopped)
	}
	if len(f.processes(t, " serve ")) != 1 {
		t.Fatal("the slot agent did not stay for its orphan timeout")
	}
}

// TestRelayedAgentIsStoppedWhenOrphaned keeps a slot out of reach beyond
// its orphan timeout: the slot stops the agent by itself, and the host says
// so once it can.
func TestRelayedAgentIsStoppedWhenOrphaned(t *testing.T) {
	t.Parallel()
	f := newRelayedFixture(t, "orphan")
	profile := call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{})
	for _, p := range profile.Profiles {
		if p.Name == "relayed" {
			seconds := uint32(2)
			p.OrphanTimeoutSeconds = &seconds
			call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: p, ExpectedRevision: &profile.Revision})
		}
	}
	item := f.start(t, "Orphan")
	startAgent(t, f.Fixture, item.Id)
	call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item.Id, Text: "work for 60s"})
	agent := func() *v1.Agent {
		return call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent
	}
	eventually(t, "the turn", func() bool { return agent().Status == v1.AgentStatus_AGENT_STATUS_BUSY })
	restore := f.block(t)
	defer restore()
	credentials := func() int {
		found, _ := filepath.Glob(filepath.Join(f.slots, "*", "root", "r", "*", "credential"))
		return len(found)
	}
	if credentials() != 1 {
		t.Fatal("no credential in the slot")
	}
	eventually(t, "the slot stopping the agent", func() bool { return credentials() == 0 })
	if !agent().Online {
		t.Fatal("the host gave up on the slot")
	}
	restore()
	eventually(t, "the agent reported stopped", func() bool { return !agent().Online })
	eventually(t, "why the agent stopped", func() bool {
		a := agent()
		// Its turn was cut short: a person should look.
		return !a.Online && a.Status == v1.AgentStatus_AGENT_STATUS_PROBLEM && strings.Contains(a.Reason, "the slot stopped the agent")
	})
	// It starts again, with the conversation it had.
	startAgent(t, f.Fixture, item.Id)
	f.prompt(t, item.Id, "back")
	if answer := lastAnswer(t, f.Fixture, item.Id); answer != "Echo: back" {
		t.Fatalf("after the orphan timeout: %q", answer)
	}
}
