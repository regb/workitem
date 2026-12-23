package daemonapi_test

import (
	"connectrpc.com/connect"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"google.golang.org/protobuf/types/known/structpb"
)

// relayedFixture is a daemon whose "relayed" profile places items on the
// directory test driver described as one that shares nothing with the
// host: their agents run through a slot agent.
type relayedFixture struct {
	sandboxFixture
}

func newRelayedFixture(t *testing.T, name string, opts ...apitest.Option) relayedFixture {
	t.Helper()
	return newRelayedBy(t, apitest.DirectoryRelayed, name, opts...)
}

func newRelayedBy(t *testing.T, kind, name string, opts ...apitest.Option) relayedFixture {
	t.Helper()
	directory := apitest.Command(t, "./internal/apitest/directory")
	// Short: the slot's sockets are under it, and socket addresses are
	// limited to about 100 bytes.
	dir, err := os.MkdirTemp("/tmp", "wr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	temp, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := apitest.New(t, append([]apitest.Option{apitest.WithAgents(), apitest.WithConfig(fmt.Sprintf("[slot_drivers.directory]\ncommand=[%q, %q]\n", directory, kind))}, opts...)...)
	repo := f.Repository(t, name)
	slots := filepath.Join(temp, "s")
	settings, _ := structpb.NewStruct(map[string]any{"dir": slots})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{
		Name: "relayed", Driver: "directory", CheckoutMode: "clone", Config: settings,
		Environment: map[string]string{"PLACED": "by-profile"},
		// The test binary stands in for wi in the slot too.
		PassEnvironment: []string{apitest.RunAsWi},
	}})
	return relayedFixture{sandboxFixture{Fixture: f, repo: repo, slots: slots}}
}

func (f relayedFixture) start(t *testing.T, title string) *v1.Item {
	t.Helper()
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: f.repo, Title: title, PlacementProfile: "relayed"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	ensured := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true})
	if ensured.Job != nil {
		apitest.Wait(t, f.Clients, ensured.Job)
	}
	got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item
	if transport := got.GetCheckout().GetClaim().GetPlacement().GetTransport(); transport != "relayed" {
		t.Fatalf("transport %q, want relayed", transport)
	}
	return item
}

// lastAnswer is the text of the item's latest message.
func lastAnswer(t *testing.T, f *apitest.Fixture, item string) string {
	t.Helper()
	messages := call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item}).Messages
	if len(messages) == 0 {
		t.Fatal("no history")
	}
	var b strings.Builder
	for _, part := range messages[len(messages)-1].Parts {
		b.WriteString(part.GetText())
	}
	return b.String()
}

// TestRelayedAgentRunsThroughItsSlotAgent runs an agent in a slot the host
// reaches only through its driver's exec: the driver runs in the slot under
// a slot agent, sees the slot's paths, reaches the daemon as its item
// through the relayed API socket, and its conversation comes back to the
// host, where history reads it.
func TestRelayedAgentRunsThroughItsSlotAgent(t *testing.T) {
	f := newRelayedFixture(t, "relayed")
	item := f.start(t, "Relayed work")
	t.Cleanup(func() {
		if t.Failed() {
			filepath.WalkDir(f.Root, func(p string, e os.DirEntry, err error) error {
				if err == nil && (strings.HasSuffix(p, ".log")) {
					data, _ := os.ReadFile(p)
					t.Logf("%s:\n%s", p, data)
				}
				return nil
			})
		}
	})
	startAgent(t, f.Fixture, item.Id)
	f.prompt(t, item.Id, "run command env")
	env := lastAnswer(t, f.Fixture, item.Id)
	for _, want := range []string{"WI_SLOT_TRANSPORT=relayed", "PLACED=by-profile", "WI_API_SOCKET=" + f.slots} {
		if !strings.Contains(env, want) {
			t.Fatalf("the agent's environment lacks %q:\n%s", want, env)
		}
	}
	// The agent's own wi reaches the daemon as its item.
	f.prompt(t, item.Id, "run command wi show --json")
	if answer := lastAnswer(t, f.Fixture, item.Id); !strings.Contains(answer, item.Id) || !strings.Contains(answer, "status: 0") {
		t.Fatalf("wi in the slot:\n%s", answer)
	}
	// Live content comes from the driver in the slot: readers on the host
	// see its question, through one subscription however many they are.
	call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item.Id, Text: "please ask me something"})
	eventually(t, "a question", func() bool { return agentsItem(t, f.Fixture, item.Id).Observation.GetAsking() })
	for range 3 {
		question := agentsSnapshot(t, f.Fixture, item.Id).Question
		if question == nil || !strings.Contains(question.Input, "Which color?") {
			t.Fatalf("pending question: %v", question)
		}
	}
	question := agentsSnapshot(t, f.Fixture, item.Id).Question
	call(t, f.Clients.Agents.AnswerQuestion, &v1.AnswerQuestionRequest{ItemId: item.Id, ToolCallId: question.Id, Answers: map[string]string{"Which color?": "Blue"}})
	eventually(t, "the answer", func() bool { return lastAnswer(t, f.Fixture, item.Id) == "Chosen: Blue" })
	log, err := os.ReadFile(filepath.Join(f.slots, apitest.DirectoryExecLog))
	if err != nil || !strings.Contains(string(log), "internal-slot-agent") {
		t.Fatalf("the driver did not run under a slot agent: %v\n%s", err, log)
	}
	// A stopped runtime leaves nothing in the slot: its credential,
	// sockets and log go with it. The conversation's copy stays.
	runtimes, _ := filepath.Glob(filepath.Join(f.slots, "*", "root", "r", "*"))
	if len(runtimes) == 0 {
		t.Fatal("no runtime directory in the slot while the agent runs")
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id, Force: true})
	eventually(t, "the runtime's files removed", func() bool {
		left, _ := filepath.Glob(filepath.Join(f.slots, "*", "root", "r", "*"))
		return len(left) == 0
	})
	if conversations, _ := filepath.Glob(filepath.Join(f.slots, "*", "root", "conversation", "*")); len(conversations) == 0 {
		t.Fatal("the conversation's copy left the slot")
	}
}

// TestRelayedTurnSettlesWithItsAnswerInHistory reads history as soon as a
// relayed agent is seen idle after its turn, the turn that starts the agent
// included: the answer is there, though the conversation is copied from the
// slot apart from the agent's events.
func TestRelayedTurnSettlesWithItsAnswerInHistory(t *testing.T) {
	f := newRelayedFixture(t, "settled")
	item := f.start(t, "Settled work")
	for i := range 4 {
		// Long enough to be seen busy.
		message := fmt.Sprintf("run command sleep 0.%d", 3+i)
		sent := call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item.Id, Text: message, StartMode: v1.AgentMode_AGENT_MODE_HEADLESS})
		if (sent.Job != nil) != (i%2 == 0) {
			t.Fatalf("message %d: start job %v", i, sent.Job)
		}
		if sent.Job != nil {
			apitest.Wait(t, f.Clients, sent.Job)
		}
		status := func() v1.AgentStatus {
			return call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent.Status
		}
		eventually(t, "the turn", func() bool { return status() == v1.AgentStatus_AGENT_STATUS_BUSY })
		deadline := time.Now().Add(apitest.AgentWait)
		for status() != v1.AgentStatus_AGENT_STATUS_IDLE {
			if time.Now().After(deadline) {
				t.Fatal("the turn did not settle")
			}
			time.Sleep(5 * time.Millisecond)
		}
		if answer := lastAnswer(t, f.Fixture, item.Id); !strings.Contains(answer, "Echo: "+message) {
			t.Fatalf("message %d settled with %q as the latest message", i, answer)
		}
		if i%2 == 1 {
			call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id, Force: true})
			eventually(t, "the agent stopped", func() bool {
				return !call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent.Online
			})
		}
	}
}

// TestRelayedReplyReachesTheNotice has a relayed agent report its turn
// ended before its reply reaches its conversation, as Claude's may: the
// asker's notice still quotes the reply, once the host's copy has it,
// rather than saying the turn gave none.
func TestRelayedReplyReachesTheNotice(t *testing.T) {
	f := newRelayedFixture(t, "late")
	asker, _ := activeItem(t, f.Fixture, f.repo, "Asker")
	startAgent(t, f.Fixture, asker.Id)
	answerer := f.start(t, "Late answerer")
	startAgent(t, f.Fixture, answerer.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + asker.Id, Target: itemAccessTarget(answerer.Id), Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	accessSend(t, accessRuntimeClients(t, f.Fixture, asker.Id), &v1.SendMessageRequest{ItemId: answerer.Id, Text: "late reply please"})
	notice := ""
	eventually(t, "the asker's notice", func() bool {
		for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: asker.Id}).Messages {
			if text := messageText(m); m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.HasPrefix(text, "wi notice:") && strings.Contains(text, "finished its turn") && strings.Contains(text, answerer.Id) {
				notice = text
				return true
			}
		}
		return false
	})
	if !strings.Contains(notice, "Its last reply:") || !strings.Contains(notice, "late reply please") || strings.Contains(notice, "did not reply") {
		t.Fatalf("the notice of the relayed turn: %s", notice)
	}
	apitest.WaitIdle(t, f.Clients, asker.Id)
	apitest.WaitIdle(t, f.Clients, answerer.Id)
}

// TestRelayedCommandRunsInTheSlotAsTheItem runs a command in a relayed slot:
// in the slot's checkout, under the item's credential written there for the
// command's life, reaching the daemon through the relayed socket.
func TestRelayedCommandRunsInTheSlotAsTheItem(t *testing.T) {
	f := newRelayedFixture(t, "relayed")
	item := f.start(t, "Relayed command")
	run := func(request *v1.RunCommandRequest) *v1.Job {
		t.Helper()
		request.ItemId = item.Id
		job := apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.RunCommand, request).Job)
		if job.GetCommand() == nil {
			t.Fatalf("job: %v", job)
		}
		return job
	}
	job := run(&v1.RunCommandRequest{Command: `pwd -P; echo "transport=$WI_SLOT_TRANSPORT"; echo "credential=$WI_ITEM_CREDENTIAL_FILE"; wi show --json; exit 3`})
	if code := job.GetCommand().ExitCode; code != 3 {
		t.Fatalf("exit code %d:\n%s", code, job.LogTail)
	}
	for _, want := range []string{f.slots, "transport=relayed", "credential=" + f.slots, item.Id} {
		if !strings.Contains(job.LogTail, want) {
			t.Errorf("output lacks %q:\n%s", want, job.LogTail)
		}
	}
	for _, line := range strings.Split(job.LogTail, "\n") {
		if path, ok := strings.CutPrefix(line, "credential="); ok {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("the slot's credential survived the command: %v", err)
			}
		}
	}
	stopped := run(&v1.RunCommandRequest{Command: "echo started; sleep 30", TimeoutSeconds: 1})
	if stopped.GetCommand().ExitCode != -1 || !strings.Contains(stopped.LogTail, "started") {
		t.Fatalf("timed out: %v", stopped)
	}
}

// TestPoolLimitHoldsBackClaimsBeyondIt fills a profile's pool: a claim
// beyond its limit is refused, in any repository, until a slot is released.
func TestPoolLimitHoldsBackClaimsBeyondIt(t *testing.T) {
	f := newRelayedFixture(t, "pooled")
	profiles := call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{})
	var profile *v1.PlacementProfile
	for _, p := range profiles.Profiles {
		if p.Name == "relayed" {
			profile = p
		}
	}
	profile.PoolLimit = 1
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: profile, ExpectedRevision: &profiles.Revision})
	first := f.start(t, "First")
	other := f.Repository(t, "other")
	second := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: other, Title: "Second", PlacementProfile: "relayed"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: second.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	request := &v1.EnsureWorkspaceRequest{ItemId: second.Id, SkipSetup: true}
	if err := refused(t, connect.CodeFailedPrecondition, f.Clients.Workspaces.EnsureWorkspace, request); !strings.Contains(err.Error(), "pool limit of 1") {
		t.Fatalf("a claim beyond the pool limit: %v", err)
	}
	if closed := call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: first.Id, Resolution: v1.Resolution_RESOLUTION_ABANDONED, Force: true}); closed.Job != nil {
		apitest.Wait(t, f.Clients, closed.Job)
	}
	if ensured := call(t, f.Clients.Workspaces.EnsureWorkspace, request); ensured.Job != nil {
		apitest.Wait(t, f.Clients, ensured.Job)
	}
}
