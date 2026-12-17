package daemonapi

import (
	"testing"

	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// Only an API key account's amount is a cost.
func TestEstimateIsMarked(t *testing.T) {
	row := func(provider, account string) coordinator.ItemUsageRow {
		return coordinator.ItemUsageRow{UsageDimensions: model.UsageDimensions{Provider: provider, Account: account}, Counters: model.TokenCounters{CostNanoUSD: 1_500}}
	}
	usage := ownUsage(coordinator.ItemUsage{Rows: []coordinator.ItemUsageRow{row("anthropic-api", "anthropic-api/work"), row("claude", "claude/main"), row("anthropic-api", "")}}).api()
	if usage.AmountMicroUsd != 5 || usage.EstimatedMicroUsd != 3 {
		t.Fatalf("%v", usage)
	}
}

func TestDelegationsOfStopsAtACycle(t *testing.T) {
	item := func(id, owner string) model.Manifest {
		return model.Manifest{ID: id, Owner: model.ItemPrincipal(owner)}
	}
	a, b, c := "01KZYHGDCECSFS4BJ2SNTQP49A", "01KZYHGDCECSFS4BJ2SNTQP49B", "01KZYHGDCECSFS4BJ2SNTQP49C"
	got := delegationsOf([]model.Manifest{item(a, c), item(c, b), item(b, a)}, a)
	if len(got) != 2 || got[0].ID != b || got[1].ID != c {
		t.Fatalf("%v", got)
	}
}
