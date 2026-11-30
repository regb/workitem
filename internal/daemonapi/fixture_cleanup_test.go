package daemonapi_test

import (
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/process"
)

// ListItems hides delegated items by default; fixture teardown must not use
// that view and leave the delegated agent running after its root is removed.
func TestFixtureStopsDelegatedAgents(t *testing.T) {
	t.Parallel()
	var runtime *model.AgentRuntime
	t.Run("fixture", func(t *testing.T) {
		f := apitest.New(t, apitest.WithAgents())
		repo := f.Repository(t, "cleanup")
		parent := newItem(t, f, repo, "parent")
		child, _ := activeItem(t, f, repo, "child")
		call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: child.Id, Owner: model.ItemPrincipal(parent.Id)})
		startAgent(t, f, child.Id)
		var err error
		runtime, err = f.App().Store.LoadAgentRuntime(child.Id)
		if err != nil || runtime == nil {
			t.Fatalf("runtime: %v %v", runtime, err)
		}
	})
	if runtime == nil {
		return
	}
	info, err := process.New().Info(runtime.HostPID)
	if err == nil && info.State != "Z" && info.StartedAs(runtime.HostStartTime) {
		t.Fatalf("delegated fixture runtime %d survived teardown", runtime.HostPID)
	}
}
