package daemonapi_test

import (
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

const headless = v1.AgentMode_AGENT_MODE_HEADLESS

// testImage is a one-pixel PNG.
var testImage = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xf8\xcf\xc0\xf0\x1f\x00\x05\x00\x01\xff\x89\x99=\x1d\x00\x00\x00\x00IEND\xaeB`\x82")

// slowItem is a new item whose fake agent behaves as model says.
func slowItem(t *testing.T, f *apitest.Fixture, model string) string {
	t.Helper()
	item := newItem(t, f, f.Repository(t, "test"), "slow start").Id
	setModel(t, f, item, model)
	return item
}

func setModel(t *testing.T, f *apitest.Fixture, item, model string) {
	t.Helper()
	call(t, f.Clients.Agents.UpdateAgentSettings, &v1.UpdateAgentSettingsRequest{ItemId: item, Settings: map[string]string{"model": model}})
}

// failedStart waits for a start that must fail within the time a real
// failure may take, far less than the start's allowance.
func failedStart(t *testing.T, f *apitest.Fixture, job *v1.Job) *v1.Job {
	t.Helper()
	done := apitest.WaitDone(t, f.Clients, job)
	if done.State != v1.JobState_JOB_STATE_FAILED {
		t.Fatalf("start did not fail: %v", done)
	}
	if !slices.ContainsFunc(done.GetPartial().GetCompleted(), func(step string) bool { return strings.Contains(step, "kept the message") }) {
		t.Fatalf("the failed start does not say it kept its message: %v", done)
	}
	return done
}

// deliveredOnce waits until item's prompts are exactly want, with nothing
// left waiting.
func deliveredOnce(t *testing.T, f *apitest.Fixture, item string, want ...string) {
	t.Helper()
	eventually(t, "the messages delivered", func() bool {
		return len(queuedIDs(t, f, item)) == 0 && len(userPrompts(t, f, item)) >= len(want)
	})
	apitest.WaitIdle(t, f.Clients, item)
	if prompts := userPrompts(t, f, item); !slices.Equal(prompts, want) {
		t.Fatalf("prompts: %q, want %q", prompts, want)
	}
}

// Every step of a start shares one allowance of two minutes, and a start
// that uses much of it still delivers its message.
func TestSlowStartDeliversItsMessage(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	if allowed := f.App().AgentStartTimeout(); allowed != 2*time.Minute {
		t.Fatalf("a start is allowed %s", allowed)
	}
	item := slowItem(t, f, "test/slow-start:1500ms")
	started := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{Prompt: "first", Mode: headless}})
	apitest.Wait(t, f.Clients, started.Job)
	deliveredOnce(t, f, item, "first")
}

// An agent that comes up after its start gave up on it still gets the
// message, once.
func TestLateAgentGetsItsMessage(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	// The start gives up after 3 seconds, and wi looks for the agent for
	// twice that: it comes up in between, with time to spare on a slow
	// machine.
	f.App().AgentRuntimeReadyTimeout = 3 * time.Second
	item := slowItem(t, f, "test/slow-start:4500ms")
	started := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{Prompt: "first", Mode: headless, ClientMessageId: "m1"}})
	if job := failedStart(t, f, started.Job); !strings.Contains(job.Error, "did not become ready within") {
		t.Fatalf("start: %v", job)
	}
	if ids := queuedIDs(t, f, item); !slices.Equal(ids, []string{"m1"}) {
		t.Fatalf("held after the failed start: %v", ids)
	}
	deliveredOnce(t, f, item, "first")
}

// A start whose driver exits, or whose process is killed, fails at once. Its
// message, images included, stays with the item, and the next start of any
// kind delivers it once.
func TestFailedStartKeepsItsMessage(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	item := slowItem(t, f, "test/exit-launch")
	image := &v1.Image{MimeType: "image/png", Data: testImage}
	start := func(id, text string) *v1.Job {
		return call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{Prompt: text, Mode: headless, ClientMessageId: id, Images: []*v1.Image{image}}}).Job
	}
	failedStart(t, f, start("m1", "first"))
	// A retry holds it once.
	failedStart(t, f, start("m1", "first"))
	held := agentsGet(t, f, item).Queued
	if len(held) != 1 || held[0].ClientMessageId != "m1" || held[0].Text != "first" || held[0].Images != 1 {
		t.Fatalf("held after the failed starts: %v", held)
	}

	// The process is killed while the driver starts.
	setModel(t, f, item, "test/slow-start:60s")
	resumed := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{SendNothing: true, Mode: headless}}).Job
	eventually(t, "the runtime's host", func() bool {
		runtime, err := f.App().Store.LoadAgentRuntime(item)
		return err == nil && runtime != nil && runtime.State == "running" && runtime.HostPID > 0 && syscall.Kill(-runtime.HostPID, syscall.SIGKILL) == nil
	})
	if job := apitest.WaitDone(t, f.Clients, resumed); job.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(job.Error, "exited before") {
		t.Fatalf("start of a killed agent: %v", job)
	}

	// Resuming sends it, and says nothing of its own.
	setModel(t, f, item, "test/model")
	resumed = call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{SendNothing: true, Mode: headless}}).Job
	apitest.Wait(t, f.Clients, resumed)
	deliveredOnce(t, f, item, "first")

	// It was delivered: neither a retry nor a restart sends it again.
	apitest.Wait(t, f.Clients, start("m1", "first"))
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item})
	if started := call(t, f.Clients.Agents.StartAgent, &v1.StartAgentRequest{ItemId: item, Mode: headless}); started.Job != nil {
		apitest.Wait(t, f.Clients, started.Job)
	}
	deliveredOnce(t, f, item, "first")
}

// A message that starts a stopped agent is kept the same way. A retry of it
// starts the agent again, and a message sent meanwhile follows it.
func TestFailedSendKeepsItsMessage(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	item := slowItem(t, f, "test/exit-launch")
	send := func(id, text string) *v1.SendMessageResponse {
		return call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item, Text: text, ClientMessageId: id, StartMode: headless})
	}
	// The first starts the item, the others its stopped agent.
	failedStart(t, f, send("m1", "first").Job)
	failedStart(t, f, send("m2", "second").Job)
	failedStart(t, f, send("m2", "second").Job)
	if ids := queuedIDs(t, f, item); !slices.Equal(ids, []string{"m1", "m2"}) {
		t.Fatalf("held: %v", ids)
	}
	setModel(t, f, item, "test/model")
	apitest.Wait(t, f.Clients, send("m2", "second").Job)
	deliveredOnce(t, f, item, "first", "second")
}

// A start without a prompt of its own opens with what an earlier one left,
// not with another startup message. What is held can be withdrawn.
func TestStartupMessageIsNotRepeated(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	item := slowItem(t, f, "test/fail-launch")
	start := func() *v1.Job {
		return call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{Mode: headless}}).Job
	}
	if job := failedStart(t, f, start()); !strings.Contains(job.Error, "refuses to launch") {
		t.Fatalf("start: %v", job)
	}
	apitest.WaitDone(t, f.Clients, start())
	held := agentsGet(t, f, item).Queued
	if len(held) != 1 {
		t.Fatalf("held: %v", held)
	}
	call(t, f.Clients.Agents.WithdrawMessage, &v1.WithdrawMessageRequest{ItemId: item, ClientMessageId: held[0].ClientMessageId})
	failedStart(t, f, start())
	setModel(t, f, item, "test/model")
	apitest.Wait(t, f.Clients, start())
	deliveredOnce(t, f, item, held[0].Text)
}

// Cancelling a start takes its message back.
func TestCancelledStartTakesItsMessageBack(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	item := slowItem(t, f, "test/slow-start:2s")
	job := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{Prompt: "first", Mode: headless}}).Job
	eventually(t, "the agent starting", func() bool {
		runtime, err := f.App().Store.LoadAgentRuntime(item)
		return err == nil && runtime != nil && runtime.State == "running"
	})
	if _, err := f.Clients.Jobs.CancelJob(t.Context(), connect.NewRequest(&v1.CancelJobRequest{JobId: job.Id})); err != nil {
		t.Fatal(err)
	}
	if done := apitest.WaitDone(t, f.Clients, job); done.State != v1.JobState_JOB_STATE_CANCELLED {
		t.Fatalf("job: %v", done)
	}
	apitest.WaitIdle(t, f.Clients, item)
	if ids, prompts := queuedIDs(t, f, item), userPrompts(t, f, item); len(ids) != 0 || len(prompts) != 0 {
		t.Fatalf("a cancelled start left %v and sent %v", ids, prompts)
	}
}

// A message the agent reports as not sent never reached it: it is kept too,
// not tried again on the same runtime, and the next one gets it.
func TestUnsentStartupMessageWaitsForTheNextRuntime(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithClaudeDriver())
	profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
	call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "claude-test", Driver: "claude"}})
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: f.Repository(t, "test"), Title: "not sent", AgentProfile: "claude-test"}).Item.Id
	setModel(t, f, item, "test/not-sent")
	job := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{Prompt: "first", Mode: headless, ClientMessageId: "m1"}}).Job
	if done := failedStart(t, f, job); !strings.Contains(done.Error, "message was not sent") {
		t.Fatalf("start: %v", done)
	}
	if ids := queuedIDs(t, f, item); !slices.Equal(ids, []string{"m1"}) {
		t.Fatalf("held: %v", ids)
	}
	// A retry while that runtime runs is told so, not that it is queued.
	retry := &v1.SendMessageRequest{ItemId: item, Text: "first", ClientMessageId: "m1", StartMode: headless}
	if err := refused(t, connect.CodeFailedPrecondition, f.Clients.Agents.SendMessage, retry); !strings.Contains(err.Error(), "message was not sent") {
		t.Fatalf("retry: %v", err)
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item, Force: true})
	setModel(t, f, item, "test/model")
	startAgent(t, f, item)
	deliveredOnce(t, f, item, "first")
}

// A message the agent itself refuses, as one without a login for its model,
// fails the start and each send with the agent's reason, and leaves an agent
// shown with that problem, which stops without force.
func TestAnAgentRefusesItsMessage(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: f.Repository(t, "test"), Title: "refused"}).Item.Id
	setModel(t, f, item, "test/no-login")
	job := call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{Prompt: "first", Mode: headless, ClientMessageId: "m1"}}).Job
	if done := failedStart(t, f, job); !strings.Contains(done.Error, "no login") {
		t.Fatalf("start: %v", done)
	}
	if ids := queuedIDs(t, f, item); !slices.Equal(ids, []string{"m1"}) {
		t.Fatalf("held: %v", ids)
	}
	if err := refused(t, connect.CodeFailedPrecondition, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item, Text: "second", ClientMessageId: "m2", Delivery: v1.Delivery_DELIVERY_PROMPT}); !strings.Contains(err.Error(), "no login") {
		t.Fatalf("send: %v", err)
	}
	if agent := agentsGet(t, f, item); agent.Status != v1.AgentStatus_AGENT_STATUS_PROBLEM {
		t.Fatalf("agent: %v", agent)
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item})
	setModel(t, f, item, "test/model")
	startAgent(t, f, item)
	deliveredOnce(t, f, item, "first")
}
