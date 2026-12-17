package daemonapi_test

import (
	"testing"
	"time"

	"connectrpc.com/connect"
	driver "github.com/regb/workitem/agentdriver/protocol"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// recordUsage counts model calls for an item.
func recordUsage(t *testing.T, f *apitest.Fixture, item, name string, at time.Time, input int64) {
	t.Helper()
	if err := f.Core().RecordModelUsage(item, "claude", "claude", []driver.UsageRecord{{Model: name, Timestamp: at, Input: input, Output: 10}}); err != nil {
		t.Fatal(err)
	}
}

func TestUsageFollowsDelegationsAndAccess(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "usage")
	parent, _ := activeItem(t, f, repo, "parent")
	agent, _ := f.AgentClients(t, parent.Id)
	child := call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Child"}).Item
	stranger := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Stranger"}).Item
	grandchild := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Grandchild"}).Item
	owner := model.ItemPrincipal(child.Id)
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: grandchild.Id, ExpectedRevision: grandchild.Revision, Owner: owner})

	now := time.Now()
	recordUsage(t, f, parent.Id, "claude-opus-5-5", now, 1_000_000)
	recordUsage(t, f, parent.Id, "claude-haiku-5-5", now, 10)
	recordUsage(t, f, child.Id, "unknown-model", now, 200)
	recordUsage(t, f, grandchild.Id, "claude-opus-5-5", now, 300)
	recordUsage(t, f, stranger.Id, "claude-opus-5-5", now.AddDate(0, 0, -3), 4000)
	recordUsage(t, f, "", "claude-opus-5-5", now, 50_000)

	shown := call(t, agent.Items.GetItem, &v1.GetItemRequest{ItemId: parent.Id}).Usage
	// $4 per million tokens in and $20 out; haiku $0.10 and $0.50.
	if own := shown.GetOwn(); own.GetInputTokens() != 1_000_010 || own.Requests != 2 || own.AmountMicroUsd != 4_000_206 || own.EstimatedMicroUsd != own.AmountMicroUsd || own.UnpricedTokens != 0 {
		t.Fatalf("own: %v", own)
	}
	if d := shown.Delegated; shown.DelegationCount != 2 || d.InputTokens != 500 || d.UnpricedTokens != 210 || d.AmountMicroUsd != 1400 {
		t.Fatalf("delegated: %v", shown)
	}

	detail := call(t, agent.TokenUsage.GetItemTokenUsage, &v1.GetItemTokenUsageRequest{ItemId: parent.Id, GroupBy: []v1.UsageDimension{v1.UsageDimension_USAGE_DIMENSION_MODEL}, IncludeDelegations: true})
	if len(detail.Rows) != 2 || detail.Rows[0].Keys[0].Value != "claude-opus-5-5" || len(detail.Delegations) != 2 || detail.HiddenDelegations != 0 {
		t.Fatalf("detail: %v", detail)
	}
	if first := detail.Delegations[0]; first.ItemId != child.Id || first.OwnerItemId != parent.Id || first.Own.InputTokens != 200 || first.Delegated.InputTokens != 300 || detail.Delegations[1].OwnerItemId != child.Id {
		t.Fatalf("delegations: %v", detail.Delegations)
	}
	refused(t, connect.CodePermissionDenied, agent.TokenUsage.GetItemTokenUsage, &v1.GetItemTokenUsageRequest{ItemId: stranger.Id})
	refused(t, connect.CodePermissionDenied, agent.TokenUsage.GetItemTokenUsage, &v1.GetItemTokenUsageRequest{ItemId: parent.Id, GroupBy: []v1.UsageDimension{v1.UsageDimension_USAGE_DIMENSION_ACCOUNT}})
	refused(t, connect.CodeInvalidArgument, agent.TokenUsage.GetItemTokenUsage, &v1.GetItemTokenUsageRequest{ItemId: parent.Id, GroupBy: []v1.UsageDimension{v1.UsageDimension_USAGE_DIMENSION_ITEM}})
	// Reading an item also reads what it delegated; querying does not.
	other, _ := f.AgentClients(t, stranger.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(stranger.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: parent.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_VIEW})
	if seen := call(t, other.TokenUsage.GetItemTokenUsage, &v1.GetItemTokenUsageRequest{ItemId: parent.Id, IncludeDelegations: true}); seen.HiddenDelegations != 0 || len(seen.Delegations) != 2 {
		t.Fatalf("granted: %v", seen)
	}
	// A delegation reads its owner, but not the owner's other delegations,
	// which still count in the owner's total.
	call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Sibling"})
	delegate, _ := f.AgentClients(t, child.Id)
	if seen := call(t, delegate.TokenUsage.GetItemTokenUsage, &v1.GetItemTokenUsageRequest{ItemId: parent.Id, IncludeDelegations: true}); seen.HiddenDelegations != 1 || len(seen.Delegations) != 2 || seen.Usage.DelegationCount != 3 {
		t.Fatalf("a delegation's view of its owner: %v", seen)
	}

	byItem := []v1.UsageDimension{v1.UsageDimension_USAGE_DIMENSION_ITEM}
	// The operator sees everything, calls for no item too.
	all := call(t, f.Clients.TokenUsage.QueryTokenUsage, &v1.QueryTokenUsageRequest{})
	if all.Total.InputTokens != 1_054_510 || len(all.Rows) != 0 || all.TimeZone == "" {
		t.Fatalf("all: %v", all)
	}
	top := call(t, f.Clients.TokenUsage.QueryTokenUsage, &v1.QueryTokenUsageRequest{GroupBy: byItem, Limit: 1})
	if len(top.Rows) != 1 || top.RowCount != 4 || top.Rows[0].Keys[0].Value != parent.Id || top.Rows[0].Keys[0].Label != parent.Title || top.Total.InputTokens != 1_004_510 {
		t.Fatalf("top: %v", top)
	}
	// An agent's query covers its item and its delegations.
	mine := call(t, agent.TokenUsage.QueryTokenUsage, &v1.QueryTokenUsageRequest{GroupBy: byItem})
	if len(mine.Rows) != 3 || mine.Total.InputTokens != 1_000_510 {
		t.Fatalf("an agent's: %v", mine)
	}
	if own := call(t, other.TokenUsage.QueryTokenUsage, &v1.QueryTokenUsageRequest{}); own.Total.InputTokens != 4000 {
		t.Fatalf("another agent's: %v", own)
	}
	refused(t, connect.CodeNotFound, agent.TokenUsage.QueryTokenUsage, &v1.QueryTokenUsageRequest{Filter: &v1.UsageFilter{ItemIds: []string{stranger.Id}}})
	refused(t, connect.CodePermissionDenied, agent.TokenUsage.QueryTokenUsage, &v1.QueryTokenUsageRequest{Filter: &v1.UsageFilter{Account: "claude/main"}})
	for filter, want := range map[*v1.UsageFilter]int64{
		{ItemIds: []string{child.Id}}:                                                 200,
		{ItemIds: []string{child.Id}, IncludeDelegations: true}:                       500,
		{Owner: model.ItemPrincipal(parent.Id)}:                                       200,
		{ItemStates: []v1.ItemState{v1.ItemState_ITEM_STATE_ACTIVE}}:                  1_000_010,
		{RepositoryId: repo, Model: "claude-haiku-5-5"}:                               10,
		{Since: timestamppb.New(now.Add(-24 * time.Hour)), Owner: model.OperatorUser}: 1_000_010,
		{Until: timestamppb.New(now.Add(-24 * time.Hour))}:                            4000,
		{Harness: "pi"}: 0,
	} {
		if got := call(t, f.Clients.TokenUsage.QueryTokenUsage, &v1.QueryTokenUsageRequest{Filter: filter}).Total.InputTokens; got != want {
			t.Errorf("%v: %d tokens, want %d", filter, got, want)
		}
	}
	for _, bad := range []*v1.QueryTokenUsageRequest{
		{TimeZone: "../etc"}, {TimeZone: "Nowhere/City"}, {Order: 9}, {GroupBy: []v1.UsageDimension{0}},
		{GroupBy: append(byItem, byItem...)}, {GroupBy: []v1.UsageDimension{1, 4, 5, 6, 7}},
		{Filter: &v1.UsageFilter{Owner: "x"}}, {Filter: &v1.UsageFilter{IncludeDelegations: true}}, {Filter: &v1.UsageFilter{ItemStates: []v1.ItemState{9}}},
		{Filter: &v1.UsageFilter{Since: timestamppb.New(now), Until: timestamppb.New(now)}},
	} {
		refused(t, connect.CodeInvalidArgument, f.Clients.TokenUsage.QueryTokenUsage, bad)
	}
}

func TestModelPricesAndRebuildAreTheOperators(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	item, _ := activeItem(t, f, f.Repository(t, "prices"), "priced")
	recordUsage(t, f, item.Id, "house-model", time.Now(), 1_000_000)
	listed := call(t, f.Clients.TokenUsage.ListModelPrices, &v1.ListModelPricesRequest{})
	if len(listed.Prices) != 0 || len(listed.BuiltinPrices) == 0 || listed.BuiltinDate == "" || len(listed.BuiltinSources) == 0 {
		t.Fatalf("prices: %v", listed)
	}
	price := &v1.ModelPrice{Provider: "claude", Model: "house-*", Rates: &v1.TokenRates{Input: 3}, Tiers: []*v1.PriceTier{{AboveTokens: 2_000_000, Rates: &v1.TokenRates{Input: 6}}}}
	put := call(t, f.Clients.TokenUsage.PutModelPrices, &v1.PutModelPricesRequest{Prices: []*v1.ModelPrice{price}, ExpectedRevision: listed.Revision})
	if len(put.Prices) != 1 || put.Prices[0].Tiers[0].AboveTokens != 2_000_000 || put.Revision == listed.Revision {
		t.Fatalf("put: %v", put)
	}
	refused(t, connect.CodeAborted, f.Clients.TokenUsage.PutModelPrices, &v1.PutModelPricesRequest{ExpectedRevision: listed.Revision})
	refused(t, connect.CodeInvalidArgument, f.Clients.TokenUsage.PutModelPrices, &v1.PutModelPricesRequest{Prices: []*v1.ModelPrice{{Provider: "claude", Model: "x"}}, ExpectedRevision: put.Revision})
	refused(t, connect.CodeNotFound, f.Clients.TokenUsage.RebuildTokenUsage, &v1.RebuildTokenUsageRequest{ItemIds: []string{"01KZYHGDCECSFS4BJ2SNTQP49W"}})

	agent, _ := f.AgentClients(t, item.Id)
	if prices := call(t, agent.TokenUsage.ListModelPrices, &v1.ListModelPricesRequest{}); len(prices.Prices) != 1 {
		t.Fatalf("an agent's prices: %v", prices)
	}
	refused(t, connect.CodePermissionDenied, agent.TokenUsage.PutModelPrices, &v1.PutModelPricesRequest{ExpectedRevision: put.Revision})
	refused(t, connect.CodePermissionDenied, agent.TokenUsage.RebuildTokenUsage, &v1.RebuildTokenUsageRequest{})

	job := apitest.Wait(t, f.Clients, call(t, f.Clients.TokenUsage.RebuildTokenUsage, &v1.RebuildTokenUsageRequest{}).Job)
	if job.GetTokenUsage() == nil {
		t.Fatalf("job: %v", job)
	}
	refused(t, connect.CodeNotFound, agent.Jobs.GetJob, &v1.GetJobRequest{JobId: job.Id})
	if own := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Usage.Own; own.AmountMicroUsd != 3_000_000 || own.UnpricedTokens != 0 {
		t.Fatalf("priced again: %v", own)
	}
}

// The test agent's answers are counted from its conversation, for the
// profile that ran it.
func TestAnAgentsTurnIsCounted(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "turns")
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Description: "Do it", GenerateTitle: true}).Item
	apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item.Id, Start: &v1.StartOptions{Mode: v1.AgentMode_AGENT_MODE_HEADLESS, Prompt: "hello"}}).Job)
	apitest.WaitHistory(t, f.Clients, item.Id, 2)
	var usage *v1.GetItemTokenUsageResponse
	eventually(t, "the turn and the title are counted", func() bool {
		usage = call(t, f.Clients.TokenUsage.GetItemTokenUsage, &v1.GetItemTokenUsageRequest{ItemId: item.Id, GroupBy: []v1.UsageDimension{v1.UsageDimension_USAGE_DIMENSION_KIND, v1.UsageDimension_USAGE_DIMENSION_AGENT_PROFILE}})
		return usage.Usage.Own.Requests >= 2 && len(usage.Rows) == 2
	})
	rows := map[string]*v1.UsageRow{}
	for _, row := range usage.Rows {
		rows[row.Keys[0].Value] = row
	}
	if turn := rows[driver.UsageRequest]; turn == nil || turn.Keys[1].Value == "" || turn.Usage.CacheReadTokens != 1000*turn.Usage.Requests || turn.Usage.NativeCostMicroUsd != 2000*turn.Usage.Requests {
		t.Fatalf("turn: %v", usage)
	}
	if title := rows[driver.UsageInvocation]; title == nil || title.Usage.InputTokens != 50 || title.Keys[1].Value != "" {
		t.Fatalf("title: %v", usage)
	}
	if c := usage.Usage.Coverage; len(c) != 1 || c[0].Harness != "pi" || c[0].Level != v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_COMPLETE {
		t.Fatalf("coverage: %v", c)
	}
}
