package daemonapi_test

import (
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// putProfile adds an agent profile.
func putProfile(t testing.TB, f *apitest.Fixture, name, driver string) {
	t.Helper()
	revision := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{}).Revision
	call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: revision, Profile: &v1.AgentProfile{Name: name, Driver: driver}})
}

// An item moves to another agent profile while no agent runs: once it has a
// conversation, only to a profile of its driver, with its settings changed
// in the same step and validated by the driver; before, to any profile.
func TestSetAgentProfile(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithClaudeDriver())
	putProfile(t, f, "pi-first", "pi")
	putProfile(t, f, "pi-second", "pi")
	putProfile(t, f, "pi-removed", "pi")
	putProfile(t, f, "claude-one", "claude")
	repository := f.Repository(t, "test")

	t.Run("before a conversation, any driver", func(t *testing.T) {
		item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repository, Title: "fresh", AgentProfile: "pi-second"}).Item
		if item.Conversation != nil {
			t.Skipf("a new item already has a conversation: %v", item.Conversation)
		}
		moved := call(t, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item.Id, AgentProfile: "claude-one", ExpectedRevision: item.Revision})
		if moved.Item.AgentProfile != "claude-one" || moved.Item.Revision <= item.Revision {
			t.Fatalf("moved: %v", moved.Item)
		}
	})

	created := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repository, Title: "agent", AgentProfile: "pi-first"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: created.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: created.Id}).Job)
	item, agent := created.Id, startAgent(t, f, created.Id)
	if agent.Driver != "pi" {
		t.Fatalf("agent driver %q", agent.Driver)
	}

	t.Run("refused while running", func(t *testing.T) {
		err := refused(t, connect.CodeFailedPrecondition, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "pi-second"})
		if !strings.Contains(err.Error(), "running") {
			t.Fatalf("error: %v", err)
		}
	})
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item})
	eventually(t, "a stopped agent", func() bool { return !agentsGet(t, f, item).Online })

	t.Run("profile must exist", func(t *testing.T) {
		refused(t, connect.CodeNotFound, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "unheard-of"})
		refused(t, connect.CodeInvalidArgument, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item})
	})

	t.Run("conversation keeps its driver", func(t *testing.T) {
		err := refused(t, connect.CodeFailedPrecondition, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "claude-one"})
		if !strings.Contains(err.Error(), `driver "pi"`) || !strings.Contains(err.Error(), "pi-first, pi-removed, pi-second") {
			t.Fatalf("error: %v", err)
		}
	})

	t.Run("settings follow the rules of UpdateAgentSettings", func(t *testing.T) {
		refused(t, connect.CodeInvalidArgument, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "pi-second", Settings: map[string]string{"reasoning": "unheard-of"}})
		refused(t, connect.CodeInvalidArgument, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "pi-second", Settings: map[string]string{"executable": "/bin/sh"}})
	})

	t.Run("the driver validates the merged config", func(t *testing.T) {
		err := refused(t, connect.CodeInvalidArgument, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "pi-second", Settings: map[string]string{"model": "test/invalid-config"}})
		if !strings.Contains(err.Error(), "does not suit") {
			t.Fatalf("error: %v", err)
		}
		if got := agentsItem(t, f, item).Item; got.AgentProfile == "pi-second" {
			t.Fatalf("a refused move was saved: %v", got)
		}
	})

	t.Run("a stale revision is refused", func(t *testing.T) {
		current := agentsItem(t, f, item).Item
		refused(t, connect.CodeAborted, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "pi-second", ExpectedRevision: current.Revision + 7})
	})

	t.Run("moves with its settings", func(t *testing.T) {
		current := agentsItem(t, f, item).Item
		moved := call(t, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "pi-second", Settings: map[string]string{"reasoning": "high"}, ExpectedRevision: current.Revision})
		if moved.Item.AgentProfile != "pi-second" || moved.Item.AgentSettings["reasoning"] != "high" || strings.Join(moved.Changed, ",") != "reasoning" {
			t.Fatalf("moved: %v", moved)
		}
		events := call(t, f.Clients.Items.ListItemEvents, &v1.ListItemEventsRequest{ItemId: item}).Events
		found := false
		for _, event := range events {
			found = found || event.Type == "agent.profile_changed" && event.Actor != ""
		}
		if !found {
			t.Fatalf("no agent.profile_changed event naming its actor: %v", events)
		}
		// The agent resumes its conversation with the new profile.
		resumed := startAgent(t, f, item)
		if !resumed.Online || resumed.Driver != "pi" {
			t.Fatalf("resumed: %v", resumed)
		}
		call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item})
		eventually(t, "a stopped agent", func() bool { return !agentsGet(t, f, item).Online })
	})

	t.Run("a removed profile asks to move", func(t *testing.T) {
		call(t, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "pi-removed"})
		revision := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{}).Revision
		call(t, f.Clients.Profiles.DeleteAgentProfile, &v1.DeleteAgentProfileRequest{Name: "pi-removed", ExpectedRevision: revision})
		_, err := f.Clients.Agents.StartAgent(t.Context(), connect.NewRequest(&v1.StartAgentRequest{ItemId: item, Mode: v1.AgentMode_AGENT_MODE_HEADLESS}))
		if err == nil || !strings.Contains(err.Error(), "wi agent profile set --item "+item) {
			t.Fatalf("start of an item whose profile was removed: %v", err)
		}
		call(t, f.Clients.Agents.SetAgentProfile, &v1.SetAgentProfileRequest{ItemId: item, AgentProfile: "pi-second"})
		if resumed := startAgent(t, f, item); !resumed.Online {
			t.Fatalf("resumed: %v", resumed)
		}
	})
}
