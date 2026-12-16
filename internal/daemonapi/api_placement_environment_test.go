package daemonapi_test

import (
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// A profile's environment reaches the commands of items placed with it, under
// the repository's default environment, which is more specific; a template's placement chooses the profile;
// claims keep the environment they were made with; and only the
// installation admin changes it.
func TestPlacementEnvironmentReachesItsItems(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	call(t, f.Clients.Repositories.UpdateEnvironment, &v1.UpdateEnvironmentRequest{RepositoryId: repo, Set: []*v1.EnvironmentVariable{{Key: "PORT", Value: "from-repository"}}})
	reviewer := &v1.PlacementProfile{Name: "reviewer", Driver: "host", Environment: map[string]string{"GH_CONFIG_DIR": "/bot/gh", "PORT": "from-placement"}}
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: reviewer})
	listed := call(t, f.Clients.Placements.ListPlacementProfiles, &v1.ListPlacementProfilesRequest{})
	for _, p := range listed.Profiles {
		if p.Name == "reviewer" && p.Environment["GH_CONFIG_DIR"] != "/bot/gh" {
			t.Fatalf("listed: %v", p)
		}
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "bad", Driver: "host", Environment: map[string]string{"WI_ID": "x"}}})
	refused(t, connect.CodeInvalidArgument, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "bad", Driver: "host", Environment: map[string]string{"A B": "x"}}})

	template := "---\ntitle: Review\nplacement: reviewer\n---\nReview."
	created := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, PromptTemplate: &v1.PromptTemplateUse{Inline: template}}).Item
	if created.Checkout.Executor != "reviewer" {
		t.Fatalf("template placement: %v", created.Checkout)
	}
	// An explicit placement wins over the template's.
	local := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, PromptTemplate: &v1.PromptTemplateUse{Inline: template}, PlacementProfile: "local"}).Item
	if local.Checkout.Executor != "local" {
		t.Fatalf("explicit placement: %v", local.Checkout)
	}
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, PromptTemplate: &v1.PromptTemplateUse{Inline: "---\nplacement: '{{who}}'\n---\nx", Variables: map[string]string{"who": "reviewer"}}})

	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: created.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: created.Id}).Job)
	run := func(item string) string {
		t.Helper()
		job := apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: item, Command: `echo "gh=${GH_CONFIG_DIR:-none} port=$PORT"`}).Job)
		if job.State != v1.JobState_JOB_STATE_SUCCEEDED {
			t.Fatalf("job: %v", job)
		}
		return job.LogTail
	}
	if out := run(created.Id); !strings.Contains(out, "gh=/bot/gh port=from-repository") {
		t.Fatalf("placed item:\n%s", out)
	}
	other, _ := activeItem(t, f, repo, "elsewhere")
	if out := run(other.Id); !strings.Contains(out, "gh=none port=from-repository") {
		t.Fatalf("local item:\n%s", out)
	}

	// The claim keeps the environment it was made with.
	reviewer.Environment = map[string]string{"GH_CONFIG_DIR": "/other/gh"}
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: reviewer})
	if out := run(created.Id); !strings.Contains(out, "gh=/bot/gh") {
		t.Fatalf("after the profile changed:\n%s", out)
	}

	// A grantee who manages the profile may relabel it, not change its
	// environment.
	agent, _ := f.AgentClients(t, other.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + other.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE, Id: "reviewer"}, Level: v1.AccessLevel_ACCESS_LEVEL_MANAGE})
	relabeled := &v1.PlacementProfile{Name: "reviewer", Driver: "host", Label: "Reviews", Environment: reviewer.Environment}
	call(t, agent.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: relabeled})
	relabeled.Environment = map[string]string{"GH_CONFIG_DIR": "/agent/gh"}
	refused(t, connect.CodePermissionDenied, agent.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: relabeled})
	relabeled.Environment = nil
	refused(t, connect.CodePermissionDenied, agent.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: relabeled})
}
