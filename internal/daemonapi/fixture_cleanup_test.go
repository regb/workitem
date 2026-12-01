package daemonapi_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/process"
)

// Credential tests may replace a real agent with a synthetic runtime. The
// original host must stop before its only process handle is overwritten.
func TestFixtureAgentClientsStopsReplacedHost(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	item, _ := startedAgent(t, f)
	original, err := f.App().Store.LoadAgentRuntime(item)
	if err != nil || original == nil || original.HostPID == 0 {
		t.Fatalf("original runtime: %v %v", original, err)
	}
	_, replacement := f.AgentClients(t, item)
	if replacement.ID == original.ID || replacement.HostPID != 0 {
		t.Fatalf("synthetic replacement: %+v", replacement)
	}
	eventually(t, "the replaced fixture host to exit", func() bool {
		info, err := process.New().Info(original.HostPID)
		return os.IsNotExist(err) || err == nil && (info.State == "Z" || !info.StartedAs(original.HostStartTime))
	})
}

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
		if _, err := os.Stat(filepath.Join(f.Root, "host-identities", fmt.Sprintf("%d-%d.json", runtime.HostPID, runtime.HostStartTime))); err != nil {
			t.Fatalf("original host identity was not recorded: %v", err)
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
