package daemonapi_test

import (
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
)

func TestSchedulesFollowRepositoryVisibility(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	ownRepo := f.Repository(t, "own")
	hiddenRepo := f.Repository(t, "hidden")
	item, _ := activeItem(t, f, ownRepo, "agent")
	agent, _ := f.AgentClients(t, item.Id)
	for _, repo := range []string{ownRepo, hiddenRepo} {
		call(t, f.Clients.Schedules.PutSchedule, &v1.PutScheduleRequest{Schedule: &v1.Schedule{RepositoryId: repo, Cron: "@daily", Template: &v1.PromptTemplateUse{Inline: "---\nagent: test\n---\nCheck"}}})
	}
	if got := call(t, f.Clients.Schedules.ListSchedules, &v1.ListSchedulesRequest{}).Schedules; len(got) != 2 {
		t.Fatalf("operator schedules: %v", got)
	}
	if got := call(t, agent.Schedules.ListSchedules, &v1.ListSchedulesRequest{}).Schedules; len(got) != 1 || got[0].RepositoryId != ownRepo {
		t.Fatalf("agent schedules: %v", got)
	}
	entry := call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(item.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_REPOSITORY, Id: hiddenRepo}, Level: v1.AccessLevel_ACCESS_LEVEL_VIEW}).Entry
	if got := call(t, agent.Schedules.ListSchedules, &v1.ListSchedulesRequest{}).Schedules; len(got) != 2 {
		t.Fatalf("granted schedules: %v", got)
	}
	call(t, f.Clients.Items.RevokeAccess, &v1.RevokeAccessRequest{EntryId: entry.Id})
	if got := call(t, agent.Schedules.ListSchedules, &v1.ListSchedulesRequest{}).Schedules; len(got) != 1 {
		t.Fatalf("revoked schedules: %v", got)
	}
}
