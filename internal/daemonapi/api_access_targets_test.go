package daemonapi_test

import (
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
)

func TestAgentSeesWildcardBranchAccess(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	item := newItem(t, f, repo, "agent")
	agent, _ := f.AgentClients(t, item.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:*", Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_BRANCH, Id: "main", RepositoryId: repo}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	entries := call(t, agent.Items.ListAccess, &v1.ListAccessRequest{}).Entries
	if len(entries) != 1 || entries[0].Subject != model.EveryItemPrincipal || entries[0].Target.Kind != v1.AccessTargetKind_ACCESS_TARGET_KIND_BRANCH || entries[0].Level != v1.AccessLevel_ACCESS_LEVEL_WRITE {
		t.Fatalf("agent's wildcard access: %v", entries)
	}
}

func itemAccessTarget(id string) *v1.AccessTarget {
	return &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: id}
}
