// Package modelsdev reads model prices from models.dev, the public catalog
// of models and what their providers charge. It is the only code that knows
// the catalog's format and names: the rest of wi has model.ModelPrice.
package modelsdev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/pricing"
)

// URL is the catalog.
const URL = "https://models.dev/api.json"

const (
	// maxBytes bounds the catalog, about 7 MB in 2026.
	maxBytes = 64 << 20
	// maxPrices bounds what is kept of it.
	maxPrices = 10_000
	timeout   = 2 * time.Minute
	// userAgent says nothing of wi or who runs it.
	userAgent = "Mozilla/5.0"
)

// Source fetches the catalog.
type Source struct {
	// URL is where the catalog is; empty is models.dev's.
	URL string
	// Client makes the request; nil is a client of the package's own.
	Client *http.Client
}

// Name is the catalog's URL, without any credentials in it.
func (s Source) Name() string {
	if s.URL == "" {
		return URL
	}
	parsed, err := url.Parse(s.URL)
	if err != nil {
		return ""
	}
	parsed.User, parsed.RawQuery, parsed.Fragment = nil, "", ""
	return parsed.String()
}

// Prices fetches the catalog and returns the prices of the providers wi
// knows, without times.
func (s Source) Prices(ctx context.Context) ([]model.ModelPrice, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	address := s.URL
	if address == "" {
		address = URL
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Accept", "application/json")
	client := s.Client
	if client == nil {
		client = &http.Client{}
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", s.Name(), response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("the catalog is larger than %d bytes", maxBytes)
	}
	return Parse(data)
}

// vendors are the model vendors whose API prices also price subscriptions:
// the catalog's provider, and who bills for its models in wi. A catalog
// without prices for one of them is not taken for a good one.
var vendors = []struct {
	provider string
	billing  []string
}{
	{"anthropic", []string{"claude", "anthropic-api", "antigravity"}},
	{"openai", []string{"chatgpt", "openai-api"}},
	{"google", []string{"gemini", "antigravity"}},
}

// sameName are the providers billed by the token that Pi, models.dev and wi
// name alike.
var sameName = []string{
	"amazon-bedrock", "azure", "cerebras", "deepseek", "google-vertex", "groq", "huggingface", "minimax", "mistral",
	"moonshotai", "opencode", "openrouter", "xai", "zai",
}

// The catalog's Anthropic provider drops retired models and never had the
// Mythos ones. This gateway resells both at Anthropic's prices, as
// anthropic/claude-opus-4.1.
const (
	gateway       = "kilo"
	gatewayPrefix = "anthropic/"
)

// anthropicWebSearch is what Anthropic charges for a thousand web searches,
// which the catalog does not say.
const anthropicWebSearch = 10

type entry struct {
	Cost         *cost `json:"cost"`
	Experimental struct {
		Modes map[string]struct {
			Cost *cost `json:"cost"`
		} `json:"modes"`
	} `json:"experimental"`
}

// cost is in USD per million tokens.
type cost struct {
	rates
	Tiers []struct {
		rates
		Tier struct {
			Type string `json:"type"`
			Size int64  `json:"size"`
		} `json:"tier"`
	} `json:"tiers"`
	// Over200k is how the catalog said the tier above 200,000 tokens before
	// it had tiers. It also repeats the first tier, whatever its size.
	Over200k *rates `json:"context_over_200k"`
}

type rates struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

// Parse maps a catalog to wi's prices. Entries that make no sense are left
// out; a catalog that lacks a vendor is refused.
func Parse(data []byte) ([]model.ModelPrice, error) {
	var providers map[string]json.RawMessage
	if err := json.Unmarshal(data, &providers); err != nil {
		return nil, fmt.Errorf("the catalog is not a JSON object of providers: %w", err)
	}
	out := []model.ModelPrice{}
	add := func(billing string, prices map[string]model.ModelPrice) {
		for name, price := range prices {
			price.Provider, price.Model = billing, name
			if pricing.Validate(price) == nil {
				out = append(out, price)
			}
		}
	}
	for _, vendor := range vendors {
		prices := providerPrices(providers[vendor.provider])
		if len(prices) == 0 {
			return nil, fmt.Errorf("the catalog has no prices of %s", vendor.provider)
		}
		if vendor.provider == "anthropic" {
			completeAnthropic(prices, providerPrices(providers[gateway]))
		}
		for _, billing := range vendor.billing {
			add(billing, prices)
		}
	}
	for _, name := range sameName {
		add(name, providerPrices(providers[name]))
	}
	if len(out) > maxPrices {
		return nil, errors.New("the catalog has too many prices")
	}
	pricing.Sort(out)
	return out, nil
}

// providerPrices are a provider's prices by model.
func providerPrices(raw json.RawMessage) map[string]model.ModelPrice {
	var provider struct {
		Models map[string]json.RawMessage `json:"models"`
	}
	if json.Unmarshal(raw, &provider) != nil {
		return nil
	}
	out := map[string]model.ModelPrice{}
	fast := map[string]model.ModelPrice{}
	for name, raw := range provider.Models {
		var e entry
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		claude := strings.Contains(name, "claude")
		if price, ok := e.Cost.price(claude); ok {
			out[name] = price
		}
		// Claude Code's driver names a model's fast mode so.
		if claude {
			if price, ok := e.Experimental.Modes["fast"].Cost.price(claude); ok {
				fast[name+"-fast"] = price
			}
		}
	}
	for name, price := range fast {
		if _, known := out[name]; !known {
			out[name] = price
		}
	}
	return out
}

// completeAnthropic adds the Claude models only the gateway has, and what
// Anthropic charges for web searches.
func completeAnthropic(prices, resold map[string]model.ModelPrice) {
	for name, price := range resold {
		name, ok := strings.CutPrefix(name, gatewayPrefix)
		if !ok {
			continue
		}
		name = strings.ReplaceAll(name, ".", "-")
		if _, known := prices[name]; !known && pricing.Validate(withName(price, name)) == nil {
			prices[name] = price
		}
	}
	// Mythos costs what Fable does, in fast mode too, which the gateway
	// does not list.
	for name, price := range prices {
		version, ok := strings.CutPrefix(name, "claude-mythos-")
		if !ok {
			continue
		}
		fable, known := prices["claude-fable-"+version]
		fast, hasFast := prices["claude-fable-"+version+"-fast"]
		if known && hasFast && fable.Rates == price.Rates {
			if _, set := prices[name+"-fast"]; !set {
				prices[name+"-fast"] = fast
			}
		}
	}
	for name, price := range prices {
		price.WebSearch = anthropicWebSearch
		prices[name] = price
	}
}

func withName(price model.ModelPrice, name string) model.ModelPrice {
	price.Provider, price.Model = gateway, name
	return price
}

// price maps a cost, if it is complete and sane.
func (c *cost) price(claude bool) (model.ModelPrice, bool) {
	if c == nil {
		return model.ModelPrice{}, false
	}
	base, ok := c.rates.tokens(claude)
	if !ok {
		return model.ModelPrice{}, false
	}
	price := model.ModelPrice{Rates: base}
	for _, tier := range c.Tiers {
		rates, ok := tier.rates.tokens(claude)
		// Without a tier it names, a model's price is wrong, not cheaper.
		if !ok || tier.Tier.Type != "context" || tier.Tier.Size <= 0 {
			return model.ModelPrice{}, false
		}
		price.Tiers = append(price.Tiers, model.PriceTier{AboveInputTokens: tier.Tier.Size, Rates: rates})
	}
	if len(c.Tiers) == 0 && c.Over200k != nil {
		rates, ok := c.Over200k.tokens(claude)
		if !ok {
			return model.ModelPrice{}, false
		}
		price.Tiers = []model.PriceTier{{AboveInputTokens: 200_000, Rates: rates}}
	}
	return price, pricing.Validate(withName(price, "model")) == nil
}

// rates maps prices by the token. Cached input without a price of its own
// costs what other input does. Only Anthropic has a second, longer cache
// lifetime: writing to it costs twice the input.
func (r rates) tokens(claude bool) (model.TokenRates, bool) {
	if r.Input == nil || r.Output == nil {
		return model.TokenRates{}, false
	}
	out := model.TokenRates{Input: *r.Input, CacheRead: *r.Input, CacheWrite: *r.Input, Output: *r.Output}
	if r.CacheRead != nil {
		out.CacheRead = *r.CacheRead
	}
	if r.CacheWrite != nil {
		out.CacheWrite = *r.CacheWrite
	}
	out.CacheWriteLong = out.CacheWrite
	if claude {
		out.CacheWriteLong = 2 * out.Input
	}
	return out, true
}
