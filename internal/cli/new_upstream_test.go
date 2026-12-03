package cli

import (
	"context"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// An agent's new item merges into the agent's own item by default, and into
// the integration branch with --no-upstream.
func TestNewUpstreamFromAnAgent(t *testing.T) {
	f := newClientFixture(t)
	parent := f.create(t, "Parent")
	agent, _ := f.api.AgentClients(t, parent.Id)
	cfg := f.cfg
	cfg.API = agent
	create := func(args ...string) *v1.Item {
		t.Helper()
		f.out.Reset()
		if code := Run(context.Background(), append([]string{"new", "--repo", f.repo, "--json"}, args...), cfg); code != ExitOK {
			t.Fatalf("wi new %v: %s", args, f.errs.String())
		}
		var created v1.CreateItemResponse
		f.decode(t, f.out.String(), &created)
		return created.Item
	}
	if got := create("--title", "Part").GetUpstream().GetItemId(); got != parent.Id {
		t.Fatalf("default upstream: %q, want the parent %s", got, parent.Id)
	}
	if got := create("--title", "Follow-up", "--no-upstream").GetUpstream(); got.GetItemId() != "" || got.GetBranch() != "" {
		t.Fatalf("--no-upstream: %v, want the integration branch", got)
	}
}
