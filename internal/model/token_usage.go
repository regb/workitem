package model

import (
	"math"
	"time"
)

// TokenCounters add up the token usage of model requests. Input, CacheRead,
// CacheWrite and Output are disjoint; CacheWriteLong is part of CacheWrite
// and Reasoning of Output.
type TokenCounters struct {
	Input          int64 `json:"input,omitempty"`
	CacheRead      int64 `json:"cache_read,omitempty"`
	CacheWrite     int64 `json:"cache_write,omitempty"`
	CacheWriteLong int64 `json:"cache_write_long,omitempty"`
	Output         int64 `json:"output,omitempty"`
	Reasoning      int64 `json:"reasoning,omitempty"`
	Requests       int64 `json:"requests,omitempty"`
	WebSearches    int64 `json:"web_searches,omitempty"`
	// CostNanoUSD is the price of the tokens by the token, in billionths of
	// a dollar: a cheap request costs less than a millionth.
	CostNanoUSD int64 `json:"cost_nano_usd,omitempty"`
	// UnpricedTokens are the tokens CostNanoUSD leaves out, of models
	// without a known price.
	UnpricedTokens int64 `json:"unpriced_tokens,omitempty"`
	// NativeCostMicroUSD is the harness's own price.
	NativeCostMicroUSD int64 `json:"native_cost_micro_usd,omitempty"`
}

func (c *TokenCounters) fields() [11]*int64 {
	return [11]*int64{&c.Input, &c.CacheRead, &c.CacheWrite, &c.CacheWriteLong, &c.Output, &c.Reasoning, &c.Requests, &c.WebSearches, &c.CostNanoUSD, &c.UnpricedTokens, &c.NativeCostMicroUSD}
}

// Tokens is every token the requests processed.
func (c TokenCounters) Tokens() int64 {
	var total TokenCounters
	for _, v := range []int64{c.Input, c.CacheRead, c.CacheWrite, c.Output} {
		total.Add(TokenCounters{Input: v})
	}
	return total.Input
}

// Add adds other, stopping at the largest integer rather than wrapping.
func (c *TokenCounters) Add(other TokenCounters) {
	to, from := c.fields(), other.fields()
	for i := range to {
		if *from[i] > 0 && *to[i] > math.MaxInt64-*from[i] {
			*to[i] = math.MaxInt64
		} else {
			*to[i] += *from[i]
		}
	}
}

// Subtract removes other, stopping at zero.
func (c *TokenCounters) Subtract(other TokenCounters) {
	to, from := c.fields(), other.fields()
	for i := range to {
		*to[i] = max(0, *to[i]-*from[i])
	}
}

// Max takes the larger value of each counter.
func (c *TokenCounters) Max(other TokenCounters) {
	to, from := c.fields(), other.fields()
	for i := range to {
		*to[i] = max(*to[i], *from[i])
	}
}

// UsageDimensions are what token usage is broken down by.
type UsageDimensions struct {
	Repository string `json:"repository,omitempty"`
	// Harness is the agent driver that made the requests.
	Harness string `json:"harness,omitempty"`
	// Provider is who bills, as in an account's name.
	Provider string `json:"provider,omitempty"`
	// Account is empty for the harness's own login.
	Account   string `json:"account,omitempty"`
	Profile   string `json:"profile,omitempty"`
	Placement string `json:"placement,omitempty"`
	Model     string `json:"model,omitempty"`
	// Kind is the usage record's: request, compaction, subagent or
	// invocation.
	Kind string `json:"kind,omitempty"`
}

// TokenRates are prices in USD per million tokens.
type TokenRates struct {
	Input          float64 `json:"input"`
	CacheRead      float64 `json:"cache_read"`
	CacheWrite     float64 `json:"cache_write"`
	CacheWriteLong float64 `json:"cache_write_long"`
	Output         float64 `json:"output"`
}

// PriceTier are the prices of a request whose whole prompt, cached input
// included, is longer than AboveInputTokens.
type PriceTier struct {
	AboveInputTokens int64      `json:"above_input_tokens"`
	Rates            TokenRates `json:"rates"`
}

// ModelPrice is what a provider charges for a model from a time on.
type ModelPrice struct {
	Provider      string      `json:"provider"`
	Model         string      `json:"model"`
	EffectiveFrom time.Time   `json:"effective_from,omitzero"`
	Rates         TokenRates  `json:"rates"`
	Tiers         []PriceTier `json:"tiers,omitempty"`
	// WebSearch is the price of a thousand web searches the provider runs.
	WebSearch float64 `json:"web_search,omitempty"`
}

// ModelPrices are the prices usage is counted at, with those that applied
// before. They were last read from Source at SyncedAt; without it, they are
// the build's own, read when it was made.
type ModelPrices struct {
	Source   string       `json:"source"`
	SyncedAt time.Time    `json:"synced_at,omitzero"`
	Prices   []ModelPrice `json:"prices"`
}
