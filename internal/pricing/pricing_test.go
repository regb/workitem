package pricing

import (
	"math"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
)

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func cost(t *testing.T, provider, name string, at time.Time, c model.TokenCounters) int64 {
	t.Helper()
	price, ok := Find(nil, provider, name, at)
	if !ok {
		t.Fatalf("no price for %s/%s", provider, name)
	}
	return Cost(price, c)
}

func TestBuiltinPrices(t *testing.T) {
	if err := Validate(builtin); err != nil {
		t.Fatal(err)
	}
	million := model.TokenCounters{Input: 1e6, CacheRead: 1e6, CacheWrite: 2e6, CacheWriteLong: 1e6, Output: 1e6, Requests: 100}
	for _, test := range []struct {
		provider, model string
		usd             float64
	}{
		{"claude", "claude-opus-5-5", 4 + 0.20 + 5 + 8 + 20},
		{"claude", "claude-opus-5-5[1m]", 37.20},
		{"claude", "claude-opus-5-5-fast", 2 * 37.20},
		{"anthropic-api", "claude-haiku-4-5-20251001", 1 + 0.10 + 1.25 + 2 + 5},
		{"antigravity", "claude-opus-5-5-high", 37.20},
		{"antigravity", "gemini-4-neon", 3 + 0.15 + 3 + 3 + 15},
		{"chatgpt", "gpt-6.2-sol", 2 + 0.10 + 2.50 + 4 + 10},
	} {
		if got := cost(t, test.provider, test.model, now, million); got != int64(math.Round(test.usd*1e9)) {
			t.Errorf("%s/%s: %d, want $%v", test.provider, test.model, got, test.usd)
		}
	}
	// A model the table lacks has no price, even when an older name begins
	// the same.
	for _, name := range []string{"claude-opus-5-9", "gpt-7", ""} {
		if price, ok := Find(nil, "claude", name, now); ok {
			t.Errorf("%q: %+v", name, price)
		}
	}
}

// Claude Code priced this real request itself: $0.0001248.
func TestCostMatchesTheHarness(t *testing.T) {
	if got := cost(t, "claude", "claude-haiku-5-5", now, model.TokenCounters{Input: 2, CacheWrite: 613, CacheWriteLong: 613, Output: 4, Requests: 1}); got != 124_800 {
		t.Fatalf("%d", got)
	}
}

func TestTiersDependOnOneRequest(t *testing.T) {
	short := cost(t, "chatgpt", "gpt-6.2-sol", now, model.TokenCounters{Input: 2000, CacheRead: 270_000, Requests: 1})
	long := cost(t, "chatgpt", "gpt-6.2-sol", now, model.TokenCounters{Input: 2001, CacheRead: 270_000, Requests: 1})
	if short != 2000*2000+270_000*100 || long != 2001*4000+270_000*200 {
		t.Fatalf("short %d, long %d", short, long)
	}
	// Two requests of half the size are short.
	if got := cost(t, "chatgpt", "gpt-6.2-sol", now, model.TokenCounters{Input: 400_000, Requests: 2}); got != 400_000*2000 {
		t.Fatalf("summed requests: %d", got)
	}
}

func TestPricesInEffectAndOverrides(t *testing.T) {
	output := model.TokenCounters{Output: 1000}
	if before, after := cost(t, "gemini", "gemini-3.8-flash", now, output), cost(t, "gemini", "gemini-3.8-flash", now.AddDate(0, 1, 0), output); after != 2*before {
		t.Fatalf("before %d, after %d", before, after)
	}
	overrides := []model.ModelPrice{
		{Provider: "claude", Model: "claude-*", Rates: model.TokenRates{Output: 1}},
		{Provider: "claude", Model: "claude-opus-*", Rates: model.TokenRates{Output: 2}},
		{Provider: "claude", Model: "claude-opus-*", EffectiveFrom: now.Add(time.Hour), Rates: model.TokenRates{Output: 3}},
	}
	for _, test := range []struct {
		name string
		at   time.Time
		want float64
	}{{"claude-new", now, 1}, {"claude-opus-5-5", now, 2}, {"claude-opus-5-5", now.Add(2 * time.Hour), 3}} {
		if price, ok := Find(overrides, "claude", test.name, test.at); !ok || price.Rates.Output != test.want {
			t.Errorf("%s at %v: %+v", test.name, test.at, price)
		}
	}
	if price, _ := Find(overrides, "anthropic-api", "claude-opus-5-5", now); price.Rates.Output != 20 {
		t.Errorf("another provider's price changed: %+v", price)
	}
}

func TestValidate(t *testing.T) {
	ok := model.ModelPrice{Provider: "p", Model: "m"}
	for name, prices := range map[string][]model.ModelPrice{
		"no model":   {{Provider: "p"}},
		"inner star": {{Provider: "p", Model: "a*b"}},
		"negative":   {{Provider: "p", Model: "m", Rates: model.TokenRates{Input: -1}}},
		"nan":        {{Provider: "p", Model: "m", Rates: model.TokenRates{Input: math.NaN()}}},
		"twice":      {ok, ok},
		"tier":       {{Provider: "p", Model: "m", Tiers: []model.PriceTier{{}}}},
	} {
		if Validate(prices) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := Validate([]model.ModelPrice{ok}); err != nil {
		t.Error(err)
	}
}
