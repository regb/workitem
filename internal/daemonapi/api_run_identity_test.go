package daemonapi_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
)

func TestRunCredentialLifetimeAndAttribution(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "identity")
	item, checkout := activeItem(t, f, repo, "run")
	binary := apitest.Build(t).Wi
	job := call(t, f.Clients.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: item.Id, Command: fmt.Sprintf("%q new --title 'from run'; sleep 0.3; echo credential=$WI_ITEM_CREDENTIAL_FILE; sleep 30", binary)}).Job
	var path string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		current := call(t, f.Clients.Jobs.GetJob, &v1.GetJobRequest{JobId: job.Id}).Job
		for _, line := range strings.Split(current.LogTail, "\n") {
			if strings.HasPrefix(line, "credential=") {
				path = strings.TrimPrefix(line, "credential=")
			}
		}
		if path != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if path == "" {
		t.Fatal("command did not expose credential")
	}
	value, err := credential.Read(path, credential.Item)
	if err != nil {
		t.Fatal(err)
	}
	token := value.Token()
	caller := f.ClientsWith(t, func() (string, error) { return token, nil })
	call(t, caller.System.GetInfo, &v1.GetInfoRequest{})
	call(t, f.Clients.Jobs.CancelJob, &v1.CancelJobRequest{JobId: job.Id})
	var ended *v1.Job
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		ended = call(t, f.Clients.Jobs.GetJob, &v1.GetJobRequest{JobId: job.Id}).Job
		if ended.State == v1.JobState_JOB_STATE_CANCELLED {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ended.State != v1.JobState_JOB_STATE_CANCELLED {
		t.Fatalf("not cancelled: %v", ended)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("credential still exists: %v", err)
	}
	refused(t, connect.CodeUnauthenticated, caller.System.GetInfo, &v1.GetInfoRequest{})
	if ended.CommandExecution.ClickedBy != model.OperatorUser || ended.CommandExecution.RanAs != model.ItemPrincipal(item.Id) {
		t.Fatalf("attribution: %v", ended)
	}
	found := false
	childID := strings.Fields(ended.LogTail)[0]
	child := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: childID}).Item
	if child.Upstream.GetItemId() != item.Id || child.Owner != model.ItemPrincipal(item.Id) {
		t.Fatalf("CLI creation under run credential did not default to caller upstream: %v", child)
	}
	for _, event := range call(t, f.Clients.Items.ListItemEvents, &v1.ListItemEventsRequest{ItemId: childID}).Events {
		if event.Actor == model.ItemPrincipal(item.Id) && event.Cause == "run:"+job.Id {
			found = true
		}
	}
	if !found {
		t.Fatalf("command's wi call not attributed to item and click: %v; events: %v", ended, call(t, f.Clients.Items.ListItemEvents, &v1.ListItemEventsRequest{ItemId: item.Id}).Events)
	}
	marker := filepath.Join(checkout.Claim.Path, "escaped")
	bg := call(t, f.Clients.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: item.Id, Command: "(sleep 1; touch escaped) >/dev/null 2>&1 &"}).Job
	apitest.Wait(t, f.Clients, bg)
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("background process survived command")
	}
	// Commands neither create nor take over a runtime.
	agent := call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}).Agent
	if agent.Online {
		t.Fatal("Run started an agent")
	}
}

func TestRunAccessIsWriteAndAsMeIsNotGrantable(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "access")
	a, _ := activeItem(t, f, repo, "caller")
	b, _ := activeItem(t, f, repo, "target")
	agent, _ := f.AgentClients(t, a.Id)
	request := &v1.RunCommandRequest{ItemId: b.Id, Command: "true"}
	refused(t, connect.CodePermissionDenied, agent.Workspaces.RunCommand, request)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(a.Id), Target: itemAccessTarget(b.Id), Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	refused(t, connect.CodePermissionDenied, agent.Workspaces.RunCommand, request)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(a.Id), Target: itemAccessTarget(b.Id), Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	apitest.Wait(t, f.Clients, call(t, agent.Workspaces.RunCommand, request).Job)
	call(t, agent.System.GetInfo, &v1.GetInfoRequest{}) // The agent credential was not replaced.
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(a.Id), Target: itemAccessTarget(b.Id), Level: v1.AccessLevel_ACCESS_LEVEL_MANAGE})
	refused(t, connect.CodePermissionDenied, agent.Workspaces.RunCommandAsMe, &v1.RunCommandAsMeRequest{ItemId: b.Id, Command: "true"})
}
