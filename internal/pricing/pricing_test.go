package pricing

import (
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
)

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func cost(t *testing.T, provider, name string, at time.Time, c model.TokenCounters) int64 {
	t.Helper()
	price, ok := NewTable(Builtin().Prices).Find(provider, name, at)
	if !ok {
		t.Fatalf("no price for %s/%s", provider, name)
	}
	return Cost(price, c)
}

func TestBuiltinPrices(t *testing.T) {
	snapshot := Builtin()
	if snapshot.Source == "" || snapshot.TakenAt.IsZero() {
		t.Fatalf("source %q, taken at %v", snapshot.Source, snapshot.TakenAt)
	}
	for _, price := range snapshot.Prices {
		if err := Validate(price); err != nil {
			t.Error(err)
		}
	}
	if data, err := snapshot.Encode(); err != nil || string(data) != string(snapshotData) {
		t.Errorf("the snapshot is not as scripts/update-prices writes it (%v)", err)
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
		{"chatgpt", "gpt-6.2-sol", 2 + 0.10 + 2.50 + 2.50 + 10},
	} {
		if got := cost(t, test.provider, test.model, now, million); got != int64(math.Round(test.usd*1e9)) {
			t.Errorf("%s/%s: %d, want $%v", test.provider, test.model, got, test.usd)
		}
	}
	// Retired models keep their prices, and Mythos costs what Fable does.
	for name, usd := range map[string]float64{"claude-opus-4-1": 15, "claude-sonnet-4-5": 3, "claude-mythos-5-2": 8, "claude-mythos-5-2-fast": 16} {
		if got := cost(t, "claude", name, now, model.TokenCounters{Input: 1e6}); got != int64(usd*1e9) {
			t.Errorf("%s: %d, want $%v", name, got, usd)
		}
	}
	// Providers of before accounts named who bills.
	for former, provider := range map[string]string{"codex": "chatgpt", "openai": "openai-api"} {
		if got, want := cost(t, former, "gpt-6.2-sol", now, million), cost(t, provider, "gpt-6.2-sol", now, million); got != want {
			t.Errorf("%s: %d, want %d", former, got, want)
		}
	}
	// A model the table lacks has no price, even when an older name begins
	// the same.
	for _, name := range []string{"claude-opus-5-9", "gpt-7", ""} {
		if price, ok := NewTable(snapshot.Prices).Find("claude", name, now); ok {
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

func TestUpdateKeepsEarlierPrices(t *testing.T) {
	price := func(name string, output float64) model.ModelPrice {
		return model.ModelPrice{Provider: "p", Model: name, Rates: model.TokenRates{Output: output}}
	}
	at := func(history []model.ModelPrice, name string, when time.Time) float64 {
		found, ok := NewTable(history).Find("p", name, when)
		if !ok {
			return -1
		}
		return found.Rates.Output
	}
	day := func(n int) time.Time { return now.AddDate(0, 0, n) }
	history := Update(nil, []model.ModelPrice{price("a", 1), price("b", 1)}, day(0))
	if len(history) != 2 || !history[0].EffectiveFrom.IsZero() {
		t.Fatalf("first: %+v", history)
	}
	if again := Update(history, []model.ModelPrice{price("b", 1), price("a", 1)}, day(1)); !reflect.DeepEqual(again, history) {
		t.Fatalf("the same prices: %+v", again)
	}
	// a changes, b is dropped, and c is new.
	history = Update(history, []model.ModelPrice{price("a", 2), price("c", 5)}, day(2))
	for _, test := range []struct {
		name string
		at   time.Time
		want float64
	}{{"a", day(-100), 1}, {"a", day(2).Add(-time.Second), 1}, {"a", day(2), 2}, {"b", day(3), 1}, {"c", day(-100), 5}, {"d", day(3), -1}} {
		if got := at(history, test.name, test.at); got != test.want {
			t.Errorf("%s at %v: %v, want %v", test.name, test.at, got, test.want)
		}
	}
	// A price that comes back is another change, and one seen by a clock
	// that went back still comes last.
	history = Update(history, []model.ModelPrice{price("a", 1)}, day(1))
	if got := at(history, "a", day(3)); got != 1 {
		t.Errorf("changed back: %v", got)
	}
	// A tier is part of the price.
	tiered := price("a", 1)
	tiered.Tiers = []model.PriceTier{{AboveInputTokens: 5, Rates: model.TokenRates{Output: 9}}}
	if found, _ := NewTable(Update(history, []model.ModelPrice{tiered}, day(4))).Find("p", "a", day(5)); len(found.Tiers) != 1 {
		t.Errorf("tier: %+v", found)
	}
	for i := range 3 * maxVersions {
		history = Update(history, []model.ModelPrice{price("a", float64(i+10))}, day(10+i))
	}
	versions := slices.DeleteFunc(history, func(p model.ModelPrice) bool { return p.Model != "a" })
	if len(versions) != maxVersions || at(versions, "a", day(0)) < 0 || at(versions, "a", day(1000)) != 3*maxVersions+9 {
		t.Errorf("%d versions: %+v", len(versions), versions)
	}
}

func TestValidate(t *testing.T) {
	for name, price := range map[string]model.ModelPrice{
		"no model": {Provider: "p"},
		"space":    {Provider: "p", Model: "a b"},
		"control":  {Provider: "p", Model: "a\x1b[m"},
		"negative": {Provider: "p", Model: "m", Rates: model.TokenRates{Input: -1}},
		"nan":      {Provider: "p", Model: "m", Rates: model.TokenRates{Input: math.NaN()}},
		"infinite": {Provider: "p", Model: "m", Rates: model.TokenRates{Output: math.Inf(1)}},
		"tier":     {Provider: "p", Model: "m", Tiers: []model.PriceTier{{}}},
	} {
		if Validate(price) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := Validate(model.ModelPrice{Provider: "p", Model: "vendor/m:free"}); err != nil {
		t.Error(err)
	}
}
