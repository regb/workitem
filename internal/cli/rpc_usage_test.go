package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func TestTokenCount(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1k", 1204: "1.2k", 1250: "1.25k", 12_340: "12.3k", 99_960: "100k", 310_400: "310k", 999_600: "1M", 48_000_000: "48M", 1_500_000_000: "1.5G"} {
		if got := tokenCount(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}

func TestUsageLine(t *testing.T) {
	partial := []*v1.UsageCoverage{{Harness: "claude", Level: v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_PARTIAL}}
	complete := []*v1.UsageCoverage{{Harness: "pi", Level: v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_COMPLETE}}
	own := &v1.TokenUsage{Requests: 3, InputTokens: 1_000_000, CacheWriteTokens: 200_000, CacheReadTokens: 48_000_000, OutputTokens: 310_000, AmountMicroUsd: 41_200_000, EstimatedMicroUsd: 41_200_000}
	for _, test := range []struct {
		usage *v1.ItemTokenUsage
		want  string
	}{
		{nil, ""},
		{&v1.ItemTokenUsage{Own: &v1.TokenUsage{}, Coverage: complete}, ""},
		{&v1.ItemTokenUsage{Own: &v1.TokenUsage{}, Coverage: partial}, "not counted (see wi usage item)"},
		{&v1.ItemTokenUsage{Own: own, DelegationCount: 3, Delegated: &v1.TokenUsage{Requests: 1, AmountMicroUsd: 12_750_000, EstimatedMicroUsd: 12_750_000}, Coverage: complete}, "1.2M in, 48M cached, 310k out, ≈ $41.20 (+ 3 delegations ≈ $12.75)"},
		{&v1.ItemTokenUsage{Own: &v1.TokenUsage{Requests: 1, InputTokens: 10, OutputTokens: 2, AmountMicroUsd: 40}, Coverage: partial}, "10 in, 0 cached, 2 out, <$0.01 [partial]"},
		{&v1.ItemTokenUsage{Own: &v1.TokenUsage{Requests: 1, InputTokens: 10, UnpricedTokens: 10}, DelegationCount: 1, Delegated: &v1.TokenUsage{Requests: 1, InputTokens: 7, UnpricedTokens: 7}}, "10 in, 0 cached, 0 out, 10 without a price (+ 1 delegation 7 tokens)"},
		{&v1.ItemTokenUsage{Own: &v1.TokenUsage{Requests: 1, AmountMicroUsd: 3_000_000, EstimatedMicroUsd: 1_000_000}}, "0 in, 0 cached, 0 out, ≈ $3.00 (of which cost $2.00)"},
	} {
		if got := usageLine(test.usage); got != test.want {
			t.Errorf("got  %q\nwant %q", got, test.want)
		}
	}
}

func TestParseUsageTime(t *testing.T) {
	zone := time.FixedZone("X", 3600)
	now := time.Date(2026, 12, 17, 23, 30, 0, 0, time.UTC)
	for value, want := range map[string]time.Time{
		"": {}, "all": {},
		"0d":         time.Date(2026, 12, 18, 0, 0, 0, 0, zone),
		"30d":        time.Date(2026, 11, 18, 0, 0, 0, 0, zone),
		"2w":         time.Date(2026, 12, 4, 0, 0, 0, 0, zone),
		"12h":        now.Add(-12 * time.Hour),
		"2026-12-01": time.Date(2026, 12, 1, 0, 0, 0, 0, zone),
	} {
		if got, err := parseUsageTime(now, value, zone); err != nil || !got.Equal(want) {
			t.Errorf("%q: %v %v, want %v", value, got, err, want)
		}
	}
	for _, bad := range []string{"soon", "-3d", "-2h", "2026-13-01"} {
		if _, err := parseUsageTime(now, bad, zone); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestRenderItemTokenUsage(t *testing.T) {
	var out bytes.Buffer
	groups, err := parseUsageDimensions("model,account")
	if err != nil {
		t.Fatal(err)
	}
	usage := func(n int64) *v1.TokenUsage {
		return &v1.TokenUsage{Requests: n, InputTokens: n, AmountMicroUsd: n * 1e6, EstimatedMicroUsd: n * 1e6}
	}
	err = renderItemTokenUsage(&out, "root", groups, &v1.GetItemTokenUsageResponse{
		Usage: &v1.ItemTokenUsage{Own: usage(1), Delegated: usage(5), DelegationCount: 3, Coverage: []*v1.UsageCoverage{{Harness: "claude", Level: v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_PARTIAL, Notes: []string{"a", "b"}}}},
		Rows:  []*v1.UsageRow{{Keys: []*v1.UsageKey{{Dimension: groups[0], Value: "m"}, {Dimension: groups[1]}}, Usage: usage(1)}},
		Delegations: []*v1.DelegationUsage{
			{ItemId: "child", Title: "A\nchild", OwnerItemId: "root", Own: usage(2), Delegated: usage(3)},
			{ItemId: "orphan", OwnerItemId: "hidden", Own: usage(0)},
			{ItemId: "grandchild", OwnerItemId: "child", Own: usage(3)},
		},
		HiddenDelegations: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"MODEL", "ACCOUNT", "(own login)", "Delegations (3)", "child  A child", "\n  grandchild", "orphan", "+ ≈ $3.00", "claude is partly counted: a; b.", "you may not view: 1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	if _, err := parseUsageDimensions("mood"); err == nil {
		t.Error("an unknown dimension was accepted")
	}
}
