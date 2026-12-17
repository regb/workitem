package daemonapi_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// A named environment applies over the repository's default to the items
// given it; giving it takes a grant for an agent and a placement isolated
// enough for it; another agent's write on an item holding it takes the grant
// too; it is not deleted while an open item holds it.
func TestNamedEnvironmentsReachTheItemsGivenThem(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	call(t, f.Clients.Repositories.UpdateEnvironment, &v1.UpdateEnvironmentRequest{RepositoryId: repo, Set: []*v1.EnvironmentVariable{{Key: "PORT", Value: "default"}, {Key: "MODE", Value: "dev"}}})
	description := "production"
	call(t, f.Clients.Repositories.PutEnvironment, &v1.PutEnvironmentRequest{RepositoryId: repo, Name: "prod", Create: true, Description: &description})
	refused(t, connect.CodeAborted, f.Clients.Repositories.PutEnvironment, &v1.PutEnvironmentRequest{RepositoryId: repo, Name: "prod", Create: true})
	refused(t, connect.CodeInvalidArgument, f.Clients.Repositories.PutEnvironment, &v1.PutEnvironmentRequest{RepositoryId: repo, Name: "default", Create: true})
	call(t, f.Clients.Repositories.UpdateEnvironment, &v1.UpdateEnvironmentRequest{RepositoryId: repo, Environment: "prod", ExpectedRevision: 1, Set: []*v1.EnvironmentVariable{{Key: "PORT", Value: "prod"}}})
	refused(t, connect.CodeNotFound, f.Clients.Repositories.UpdateEnvironment, &v1.UpdateEnvironmentRequest{RepositoryId: repo, Environment: "missing", Set: []*v1.EnvironmentVariable{{Key: "PORT", Value: "x"}}})

	// An environment may ask for more isolation than the local placement has.
	process := "process"
	call(t, f.Clients.Repositories.PutEnvironment, &v1.PutEnvironmentRequest{RepositoryId: repo, Name: "deploy", Create: true, MinIsolation: &process})
	call(t, f.Clients.Repositories.UpdateEnvironment, &v1.UpdateEnvironmentRequest{RepositoryId: repo, Environment: "deploy", ExpectedRevision: 1, Set: []*v1.EnvironmentVariable{{Key: "TOKEN", Secret: "deploy-token"}}})
	err := refused(t, connect.CodeFailedPrecondition, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Deploy", Environment: "deploy"})
	if !strings.Contains(err.Error(), "needs isolation process") {
		t.Fatalf("isolation refusal: %v", err)
	}
	refused(t, connect.CodeNotFound, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Nowhere", Environment: "missing"})

	held := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Prod", Environment: "prod"}).Item
	if held.Environment != "prod" || held.EnvironmentChosenBy == "" {
		t.Fatalf("created: %v", held)
	}
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: held.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: held.Id}).Job)
	run := func(item string) string {
		t.Helper()
		job := apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: item, Command: `echo "port=$PORT mode=$MODE"`}).Job)
		if job.State != v1.JobState_JOB_STATE_SUCCEEDED {
			t.Fatalf("job: %v", job)
		}
		return job.LogTail
	}
	if out := run(held.Id); !strings.Contains(out, "port=prod mode=dev") {
		t.Fatalf("item with prod:\n%s", out)
	}
	other, _ := activeItem(t, f, repo, "other")
	if out := run(other.Id); !strings.Contains(out, "port=default mode=dev") {
		t.Fatalf("item without:\n%s", out)
	}

	listed := call(t, f.Clients.Repositories.ListEnvironments, &v1.ListEnvironmentsRequest{RepositoryId: repo}).Environments
	names := []string{}
	for _, e := range listed {
		names = append(names, e.Name)
		switch e.Name {
		case "prod":
			if !slices.Equal(e.ItemIds, []string{held.Id}) || e.Description != "production" || !slices.Equal(e.Variables, []string{"PORT"}) || e.MinIsolation != "" {
				t.Fatalf("prod: %v", e)
			}
		case "deploy":
			if !slices.Equal(e.SecretVariables, []string{"TOKEN"}) || e.MinIsolation != "process" {
				t.Fatalf("deploy: %v", e)
			}
		}
	}
	if !slices.Equal(names, []string{"default", "deploy", "prod"}) {
		t.Fatalf("names: %v", names)
	}
	refused(t, connect.CodeFailedPrecondition, f.Clients.Repositories.DeleteEnvironment, &v1.DeleteEnvironmentRequest{RepositoryId: repo, Name: "prod"})

	// An agent gives an environment only with a grant, and works in another
	// item holding one only with it too; its own item is exempt.
	agent, _ := f.AgentClients(t, other.Id)
	refused(t, connect.CodePermissionDenied, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Mine", Environment: "prod"})
	refused(t, connect.CodePermissionDenied, agent.Repositories.GetEnvironment, &v1.GetEnvironmentRequest{RepositoryId: repo, Environment: "prod"})
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + other.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: held.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	refused(t, connect.CodePermissionDenied, agent.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: held.Id, Command: "true"})
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + other.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ENVIRONMENT, Id: "prod", RepositoryId: repo}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	apitest.Wait(t, f.Clients, call(t, agent.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: held.Id, Command: "true"}).Job)
	mine := call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Mine", Environment: "prod"}).Item
	if mine.EnvironmentChosenBy != "item:"+other.Id {
		t.Fatalf("chosen by: %v", mine)
	}
	call(t, agent.Repositories.GetEnvironment, &v1.GetEnvironmentRequest{RepositoryId: repo, Environment: "prod"})

	// Taking it away lets the environment go.
	none := ""
	for _, id := range []string{held.Id, mine.Id} {
		if got := call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: id, Environment: &none}).Item; got.Environment != "" || got.EnvironmentChosenBy != "" {
			t.Fatalf("no environment: %v", got)
		}
	}
	call(t, f.Clients.Repositories.DeleteEnvironment, &v1.DeleteEnvironmentRequest{RepositoryId: repo, Name: "prod"})
	refused(t, connect.CodeNotFound, f.Clients.Repositories.GetEnvironment, &v1.GetEnvironmentRequest{RepositoryId: repo, Environment: "prod"})
}

// A change to a named environment concerns only the running agents of the
// items that hold it; a change to the default concerns them all.
func TestEnvironmentChangesNameTheAgentsTheyConcern(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	call(t, f.Clients.Repositories.PutEnvironment, &v1.PutEnvironmentRequest{RepositoryId: repo, Name: "prod", Create: true})
	plain, _ := activeItem(t, f, repo, "plain")
	startAgent(t, f, plain.Id)
	named := call(t, f.Clients.Repositories.UpdateEnvironment, &v1.UpdateEnvironmentRequest{RepositoryId: repo, Environment: "prod", ExpectedRevision: 1, Set: []*v1.EnvironmentVariable{{Key: "A", Value: "1"}}})
	if len(named.StaleAgents) != 0 {
		t.Fatalf("named: %v", named.StaleAgents)
	}
	byDefault := call(t, f.Clients.Repositories.UpdateEnvironment, &v1.UpdateEnvironmentRequest{RepositoryId: repo, Set: []*v1.EnvironmentVariable{{Key: "A", Value: "1"}}})
	if len(byDefault.StaleAgents) != 1 || byDefault.StaleAgents[0].ItemId != plain.Id {
		t.Fatalf("default: %v", byDefault.StaleAgents)
	}
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: plain.Id})
}

// An environment that holds a secret works on any placement unless it asks
// for isolation; one that does gives its variables to nothing wi starts on a
// less isolated placement, whenever the requirement came.
func TestEnvironmentIsolationIsAskedForAndHoldsForEveryProcess(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	call(t, f.Clients.Secrets.SetSecret, &v1.SetSecretRequest{Name: "logs", Value: []byte("secret-value")})
	call(t, f.Clients.Repositories.UpdateCheckoutSetup, &v1.UpdateCheckoutSetupRequest{RepositoryId: repo, Setup: &v1.CheckoutSetup{Run: `echo "setup=$TOKEN"`, Trust: v1.SetupTrust_SETUP_TRUST_ALWAYS, TimeoutSeconds: 120}})
	call(t, f.Clients.Repositories.PutEnvironment, &v1.PutEnvironmentRequest{RepositoryId: repo, Name: "prod", Create: true})
	updated := call(t, f.Clients.Repositories.UpdateEnvironment, &v1.UpdateEnvironmentRequest{RepositoryId: repo, Environment: "prod", ExpectedRevision: 1, Set: []*v1.EnvironmentVariable{{Key: "TOKEN", Secret: "logs"}}})
	give := func(title string) *v1.Item {
		t.Helper()
		item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: title, Environment: "prod"}).Item
		call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
		return item
	}
	ensure := func(item string) *v1.Job {
		t.Helper()
		return apitest.WaitDone(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item}).Job)
	}
	run := func(item string) *v1.Job {
		t.Helper()
		return apitest.WaitDone(t, f.Clients, call(t, f.Clients.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: item, Command: `echo "run=$TOKEN"`}).Job)
	}
	held, waiting := give("Held"), give("Waiting")
	if job := ensure(held.Id); job.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatalf("ensure: %v", job)
	}
	if job := run(held.Id); job.State != v1.JobState_JOB_STATE_SUCCEEDED || !strings.Contains(job.LogTail, "run=secret-value") {
		t.Fatalf("run: %v", job)
	}

	process := "process"
	call(t, f.Clients.Repositories.PutEnvironment, &v1.PutEnvironmentRequest{RepositoryId: repo, Name: "prod", ExpectedRevision: updated.Revision, MinIsolation: &process})
	for what, job := range map[string]*v1.Job{"run": run(held.Id), "setup": ensure(waiting.Id)} {
		if job.State != v1.JobState_JOB_STATE_FAILED || !strings.Contains(job.String(), "needs isolation process") || strings.Contains(job.String(), "secret-value") {
			t.Fatalf("%s: %v", what, job)
		}
	}
	// An agent's start fails in its job or at once, depending on what it
	// finds to do first; a terminal's stream ends with the refusal.
	started, err := f.Clients.Agents.StartAgent(t.Context(), connect.NewRequest(&v1.StartAgentRequest{ItemId: held.Id, Mode: v1.AgentMode_AGENT_MODE_HEADLESS}))
	reason := fmt.Sprint(err)
	if err == nil {
		job := apitest.WaitDone(t, f.Clients, started.Msg.Job)
		if job.State != v1.JobState_JOB_STATE_FAILED {
			t.Fatalf("agent: %v", job)
		}
		reason = job.Error
	}
	if !strings.Contains(reason, "needs isolation process") {
		t.Fatalf("agent: %s", reason)
	}
	stream, err := f.Clients.Workspaces.OpenTerminal(t.Context(), connect.NewRequest(&v1.OpenTerminalRequest{ItemId: held.Id, Rows: 25, Columns: 90}))
	if err == nil {
		defer stream.Close()
		if stream.Receive() {
			t.Fatalf("terminal opened: %v", stream.Msg())
		}
		err = stream.Err()
	}
	if err == nil || !strings.Contains(err.Error(), "needs isolation process") {
		t.Fatalf("terminal: %v", err)
	}
}

// Deleting an environment leaves nothing that an environment created later
// under its name would pick up: no access, and no closed item holding it.
func TestDeletingAnEnvironmentForgetsItsName(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	create := func(name string) {
		t.Helper()
		call(t, f.Clients.Repositories.PutEnvironment, &v1.PutEnvironmentRequest{RepositoryId: repo, Name: name, Create: true})
		call(t, f.Clients.Repositories.UpdateEnvironment, &v1.UpdateEnvironmentRequest{RepositoryId: repo, Environment: name, ExpectedRevision: 1, Set: []*v1.EnvironmentVariable{{Key: "A", Value: "1"}}})
	}
	create("prod")
	create("other")
	worker, _ := activeItem(t, f, repo, "worker")
	agent, _ := f.AgentClients(t, worker.Id)
	for _, name := range []string{"prod", "other"} {
		call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + worker.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ENVIRONMENT, Id: name, RepositoryId: repo}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	}
	closed := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Closed", Environment: "prod"}).Item
	refused(t, connect.CodeFailedPrecondition, f.Clients.Repositories.DeleteEnvironment, &v1.DeleteEnvironmentRequest{RepositoryId: repo, Name: "prod"})
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: closed.Id, State: v1.ItemState_ITEM_STATE_CLOSED, Resolution: v1.Resolution_RESOLUTION_COMPLETED})
	call(t, f.Clients.Repositories.DeleteEnvironment, &v1.DeleteEnvironmentRequest{RepositoryId: repo, Name: "prod"})
	create("prod")

	if got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: closed.Id}).Item; got.Environment != "" || got.EnvironmentChosenBy != "" {
		t.Fatalf("closed item still holds it: %v", got)
	}
	refused(t, connect.CodePermissionDenied, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Again", Environment: "prod"})
	call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Other", Environment: "other"})
	call(t, f.Clients.Repositories.DeleteEnvironment, &v1.DeleteEnvironmentRequest{RepositoryId: repo, Name: "prod"})
}
