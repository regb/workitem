package modelsdev

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/pricing"
)

func sample(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// changed is the sample with a change made to it.
func changed(t *testing.T, change func(catalog map[string]any)) []byte {
	t.Helper()
	var catalog map[string]any
	if err := json.Unmarshal(sample(t), &catalog); err != nil {
		t.Fatal(err)
	}
	change(catalog)
	data, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func models(catalog map[string]any, provider string) map[string]any {
	return catalog[provider].(map[string]any)["models"].(map[string]any)
}

func parse(t *testing.T, data []byte) map[string]model.ModelPrice {
	t.Helper()
	prices, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]model.ModelPrice{}
	for _, price := range prices {
		key := price.Provider + "/" + price.Model
		if _, twice := out[key]; twice || !price.EffectiveFrom.IsZero() || pricing.Validate(price) != nil {
			t.Fatalf("%+v", price)
		}
		out[key] = price
	}
	return out
}

func TestParseMapsTheCatalog(t *testing.T) {
	prices := parse(t, sample(t))
	for name, want := range map[string]model.TokenRates{
		// Twice the input for the long cache, by who bills.
		"claude/claude-opus-5-5":               {Input: 4, CacheRead: 0.2, CacheWrite: 5, CacheWriteLong: 8, Output: 20},
		"anthropic-api/claude-opus-5-5":        {Input: 4, CacheRead: 0.2, CacheWrite: 5, CacheWriteLong: 8, Output: 20},
		"antigravity/claude-opus-5-5":          {Input: 4, CacheRead: 0.2, CacheWrite: 5, CacheWriteLong: 8, Output: 20},
		"openrouter/anthropic/claude-opus-5.5": {Input: 4, CacheRead: 0.2, CacheWrite: 5, CacheWriteLong: 8, Output: 20},
		"claude/claude-opus-5-5-fast":          {Input: 8, CacheRead: 0.4, CacheWrite: 10, CacheWriteLong: 16, Output: 40},
		"claude/claude-haiku-4-5-20251001":     {Input: 1, CacheRead: 0.1, CacheWrite: 1.25, CacheWriteLong: 2, Output: 5},
		"claude/claude-opus-4-1":               {Input: 15, CacheRead: 1.5, CacheWrite: 18.75, CacheWriteLong: 30, Output: 75},
		"anthropic-api/claude-mythos-5-2":      {Input: 8, CacheRead: 0.2, CacheWrite: 10, CacheWriteLong: 16, Output: 40},
		"claude/claude-mythos-5-2-fast":        {Input: 16, CacheRead: 0.4, CacheWrite: 20, CacheWriteLong: 32, Output: 80},
		"chatgpt/gpt-6.2-sol":                  {Input: 2, CacheRead: 0.1, CacheWrite: 2.5, CacheWriteLong: 2.5, Output: 10},
		"openai-api/gpt-6.2-sol":               {Input: 2, CacheRead: 0.1, CacheWrite: 2.5, CacheWriteLong: 2.5, Output: 10},
		// Without cache prices, cached input costs what other input does.
		"chatgpt/gpt-5.5-pro":       {Input: 30, CacheRead: 30, CacheWrite: 30, CacheWriteLong: 30, Output: 180},
		"gemini/gemini-4-neon":      {Input: 3, CacheRead: 0.15, CacheWrite: 3, CacheWriteLong: 3, Output: 15},
		"antigravity/gemini-4-neon": {Input: 3, CacheRead: 0.15, CacheWrite: 3, CacheWriteLong: 3, Output: 15},
		"xai/grok-4.7":              {Input: 2, CacheRead: 0.5, CacheWrite: 2, CacheWriteLong: 2, Output: 6},
	} {
		if got, ok := prices[name]; !ok || got.Rates != want {
			t.Errorf("%s: %+v, want %+v", name, got.Rates, want)
		}
	}
	if p := prices["claude/claude-opus-4-1"]; p.WebSearch != 10 {
		t.Errorf("web searches: %+v", p)
	}
	if p := prices["openrouter/anthropic/claude-opus-5.5"]; p.WebSearch != 0 {
		t.Errorf("another provider's web searches: %+v", p)
	}
	for name, want := range map[string]model.PriceTier{
		"chatgpt/gpt-6.2-sol":           {AboveInputTokens: 272_000, Rates: model.TokenRates{Input: 4, CacheRead: 0.2, CacheWrite: 5, CacheWriteLong: 5, Output: 15}},
		"claude/claude-haiku-5-5":       {AboveInputTokens: 100_000, Rates: model.TokenRates{Input: 0.5, CacheRead: 0.05, CacheWrite: 0.625, CacheWriteLong: 1, Output: 2.5}},
		"gemini/gemini-3.1-pro-preview": {AboveInputTokens: 200_000, Rates: model.TokenRates{Input: 4, CacheRead: 0.4, CacheWrite: 4, CacheWriteLong: 4, Output: 18}},
	} {
		if got := prices[name].Tiers; len(got) != 1 || got[0] != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	for name := range prices {
		for _, unwanted := range []string{"kilo/", "github-copilot/", "anthropic/", "openai/", "google/", "chatgpt/gpt-image-2"} {
			if strings.HasPrefix(name, unwanted) {
				t.Errorf("%s is priced", name)
			}
		}
	}
}

func TestParseLeavesOutWhatMakesNoSense(t *testing.T) {
	for name, entry := range map[string]any{
		"not an object":  "x",
		"no cost":        map[string]any{},
		"no output":      map[string]any{"cost": map[string]any{"input": 1}},
		"text":           map[string]any{"cost": map[string]any{"input": "1", "output": 1}},
		"negative":       map[string]any{"cost": map[string]any{"input": -1, "output": 1}},
		"negative cache": map[string]any{"cost": map[string]any{"input": 1, "output": 1, "cache_read": -1}},
		"enormous":       map[string]any{"cost": map[string]any{"input": 1e9, "output": 1}},
		"unknown tier":   map[string]any{"cost": map[string]any{"input": 1, "output": 1, "tiers": []any{map[string]any{"input": 2, "output": 2, "tier": map[string]any{"type": "moon", "size": 5}}}}},
		"tier from 0":    map[string]any{"cost": map[string]any{"input": 1, "output": 1, "tiers": []any{map[string]any{"input": 2, "output": 2, "tier": map[string]any{"type": "context"}}}}},
		"partial tier":   map[string]any{"cost": map[string]any{"input": 1, "output": 1, "tiers": []any{map[string]any{"input": 2, "tier": map[string]any{"type": "context", "size": 5}}}}},
	} {
		prices := parse(t, changed(t, func(c map[string]any) { models(c, "openai")["odd"] = entry }))
		if price, ok := prices["chatgpt/odd"]; ok {
			t.Errorf("%s: %+v", name, price)
		}
		if _, ok := prices["chatgpt/gpt-6.2-sol"]; !ok {
			t.Errorf("%s: its provider's other models have no price", name)
		}
	}
	prices := parse(t, changed(t, func(c map[string]any) {
		models(c, "openai")["two words"] = models(c, "openai")["gpt-6.2-sol"]
		c["xai"] = []any{1}
		// The older way to say a tier.
		models(c, "openai")["old"] = map[string]any{"cost": map[string]any{"input": 1, "output": 1, "context_over_200k": map[string]any{"input": 2, "output": 2}}}
	}))
	if _, ok := prices["chatgpt/two words"]; ok {
		t.Error("a name with a space is priced")
	}
	if got := prices["chatgpt/old"].Tiers; len(got) != 1 || got[0].AboveInputTokens != 200_000 || got[0].Rates.Input != 2 {
		t.Errorf("context_over_200k: %+v", got)
	}
}

func TestParseRefusesAnotherDocument(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":                      nil,
		"a page":                     []byte("<html>"),
		"a list":                     []byte("[]"),
		"an object":                  []byte("{}"),
		"a catalog without a vendor": changed(t, func(c map[string]any) { delete(c, "anthropic") }),
		"a vendor without prices":    changed(t, func(c map[string]any) { c["google"].(map[string]any)["models"] = map[string]any{} }),
	} {
		if prices, err := Parse(data); err == nil {
			t.Errorf("%s: %d prices", name, len(prices))
		}
	}
}

func TestPricesFetchesAnonymously(t *testing.T) {
	var seen *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		_, _ = w.Write(sample(t))
	}))
	defer server.Close()
	prices, err := Source{URL: server.URL + "/api.json", Client: server.Client()}.Prices(t.Context())
	if err != nil || len(prices) == 0 {
		t.Fatalf("%d prices, %v", len(prices), err)
	}
	if seen.Method != http.MethodGet || seen.ContentLength != 0 || seen.URL.RawQuery != "" {
		t.Fatalf("request: %+v", seen)
	}
	for name, values := range seen.Header {
		switch name + ": " + strings.Join(values, ",") {
		case "User-Agent: Mozilla/5.0", "Accept: application/json", "Accept-Encoding: gzip":
		default:
			t.Errorf("header %s: %v", name, values)
		}
	}
}

func TestPricesFails(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"an error": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"a page":   func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"too much": func(w http.ResponseWriter, _ *http.Request) {
			block := []byte(strings.Repeat(" ", 1<<20))
			for range maxBytes>>20 + 1 {
				if _, err := w.Write(block); err != nil {
					return
				}
			}
		},
	} {
		server := httptest.NewServer(handler)
		if _, err := (Source{URL: server.URL}).Prices(t.Context()); err == nil {
			t.Errorf("%s: no error", name)
		}
		server.Close()
		if _, err := (Source{URL: server.URL}).Prices(t.Context()); err == nil {
			t.Errorf("%s: no error from a closed server", name)
		}
	}
	waiting := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer waiting.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := (Source{URL: waiting.URL}).Prices(ctx); err == nil {
		t.Error("a server that does not answer: no error")
	}
}

func TestNameHidesCredentials(t *testing.T) {
	if got := (Source{}).Name(); got != URL {
		t.Error(got)
	}
	if got := (Source{URL: "https://me:secret@mirror.example/api.json?token=x"}).Name(); got != "https://mirror.example/api.json" {
		t.Error(got)
	}
}
