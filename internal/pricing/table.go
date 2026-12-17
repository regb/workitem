package pricing

import (
	"time"

	"github.com/regb/workitem/internal/model"
)

// TableDate is when the built-in prices were last checked against their
// sources.
const TableDate = "2026-12-17"

// Sources are the pages the built-in prices come from.
var Sources = []string{
	"https://platform.claude.com/docs/en/about-claude/pricing",
	"https://developers.openai.com/api/docs/pricing",
	"https://aistudio.google.com/docs/pricing",
}

// builtin holds list prices by the token, per provider: who bills. A
// subscription's are its vendor's API prices, for the estimate of what its
// use would have cost.
var builtin = table()

func table() []model.ModelPrice {
	var out []model.ModelPrice
	add := func(providers []string, prices []model.ModelPrice) {
		for _, provider := range providers {
			for _, price := range prices {
				price.Provider = provider
				out = append(out, price)
			}
		}
	}
	add([]string{"claude", "anthropic-api", "antigravity"}, anthropic())
	add([]string{"chatgpt", "openai-api"}, openAI())
	add([]string{"gemini", "antigravity"}, google())
	return out
}

// anthropic: writes to the 5-minute cache cost 1.25 times the input, to the
// 1-hour cache twice; a read costs a share of it that depends on the model.
func anthropic() []model.ModelPrice {
	rates := func(input, read, output float64) model.TokenRates {
		return model.TokenRates{Input: input, CacheRead: read, CacheWrite: input * 1.25, CacheWriteLong: input * 2, Output: output}
	}
	price := func(name string, input, read, output float64) model.ModelPrice {
		return model.ModelPrice{Model: name, Rates: rates(input, read, output), WebSearch: 10}
	}
	haiku := price("claude-haiku-5-5", 0.10, 0.01, 0.50)
	haiku.Tiers = []model.PriceTier{{AboveInputTokens: 100_000, Rates: rates(0.50, 0.05, 2.50)}}
	return []model.ModelPrice{
		price("claude-fable-5-2", 8, 0.20, 40),
		price("claude-fable-5-2-fast", 16, 0.40, 80),
		price("claude-mythos-5-2", 8, 0.20, 40),
		price("claude-mythos-5-2-fast", 16, 0.40, 80),
		price("claude-fable-5-1", 10, 0.25, 50),
		price("claude-mythos-5-1", 10, 0.25, 50),
		price("claude-fable-5", 10, 1, 50),
		price("claude-mythos-5", 10, 1, 50),
		price("claude-opus-5-5", 4, 0.20, 20),
		price("claude-opus-5-5-fast", 8, 0.40, 40),
		price("claude-opus-5", 5, 0.50, 25),
		price("claude-opus-5-fast", 10, 1, 50),
		price("claude-opus-4-8", 5, 0.50, 25),
		price("claude-opus-4-7", 5, 0.50, 25),
		price("claude-opus-4-6", 5, 0.50, 25),
		price("claude-opus-4-5", 5, 0.50, 25),
		price("claude-opus-4-1", 15, 1.50, 75),
		price("claude-sonnet-5-5", 2, 0.10, 10),
		price("claude-sonnet-5", 2, 0.20, 10),
		price("claude-sonnet-4-6", 3, 0.30, 15),
		price("claude-sonnet-4-5", 3, 0.30, 15),
		haiku,
		price("claude-haiku-4-5", 1, 0.10, 5),
	}
}

// openAI: a request with more than 272K input tokens pays the long-context
// prices for all of it. Models without a cache-write price are not charged
// for writes apart from the input.
func openAI() []model.ModelPrice {
	const longContext = 272_000
	// written models charge 1.25 times the input for a cache write, and
	// twice for a long one.
	written := func(input, read, output float64) model.TokenRates {
		return model.TokenRates{Input: input, CacheRead: read, CacheWrite: input * 1.25, CacheWriteLong: input * 2, Output: output}
	}
	plain := func(input, read, output float64) model.TokenRates {
		return model.TokenRates{Input: input, CacheRead: read, CacheWrite: input, CacheWriteLong: input, Output: output}
	}
	// Long-context input costs twice as much, and output half as much again.
	tiered := func(name string, rates func(_, _, _ float64) model.TokenRates, input, read, output float64) model.ModelPrice {
		return model.ModelPrice{Model: name, Rates: rates(input, read, output), WebSearch: 10, Tiers: []model.PriceTier{{AboveInputTokens: longContext, Rates: rates(2*input, 2*read, 1.5*output)}}}
	}
	flat := func(name string, input, read, output float64) model.ModelPrice {
		return model.ModelPrice{Model: name, Rates: plain(input, read, output), WebSearch: 10}
	}
	return []model.ModelPrice{
		tiered("gpt-6.3-astra", written, 8, 0.40, 40),
		tiered("gpt-6.2-astra", written, 8, 0.40, 40),
		tiered("gpt-6-astra", written, 10, 1, 50),
		tiered("gpt-6.2-sol", written, 2, 0.10, 10),
		tiered("gpt-6.1-sol", written, 2, 0.10, 10),
		tiered("gpt-6-sol", written, 2, 0.20, 10),
		tiered("gpt-6.1-terra", written, 1, 0.05, 5),
		tiered("gpt-6-luna", written, 0.10, 0.01, 0.50),
		tiered("gpt-5.6-sol", written, 5, 0.50, 30),
		tiered("gpt-5.6-terra", written, 2, 0.20, 12),
		tiered("gpt-5.6-luna", written, 0.20, 0.02, 1.20),
		tiered("gpt-5.5", plain, 5, 0.50, 30),
		tiered("gpt-5.5-pro", plain, 30, 30, 180),
		tiered("gpt-5.4", plain, 2.50, 0.25, 15),
		tiered("gpt-5.4-pro", plain, 30, 30, 180),
		flat("gpt-5.4-mini", 0.75, 0.075, 4.50),
		flat("gpt-5.4-nano", 0.20, 0.02, 1.25),
		flat("gpt-5.3-codex", 1.75, 0.175, 14),
		flat("gpt-5.2", 1.75, 0.175, 14),
		flat("gpt-5.2-pro", 21, 21, 168),
		flat("gpt-5.1", 1.25, 0.125, 10),
	}
}

// google: text prices. A cached context also pays for its storage by the
// hour, which token counts do not show.
func google() []model.ModelPrice {
	rates := func(input, read, output float64) model.TokenRates {
		return model.TokenRates{Input: input, CacheRead: read, CacheWrite: input, CacheWriteLong: input, Output: output}
	}
	price := func(name string, input, read, output float64) model.ModelPrice {
		return model.ModelPrice{Model: name, Rates: rates(input, read, output)}
	}
	// The introductory prices of these two end with 2026.
	from2027 := func(p model.ModelPrice) model.ModelPrice {
		p.EffectiveFrom = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		return p
	}
	pro := price("gemini-3.1-pro-preview", 2, 0.20, 12)
	pro.Tiers = []model.PriceTier{{AboveInputTokens: 200_000, Rates: rates(4, 0.40, 18)}}
	return []model.ModelPrice{
		price("gemini-4-carbon", 4, 0.20, 20),
		price("gemini-4-neon", 3, 0.15, 15),
		price("gemini-4-hydrogen", 1.50, 0.075, 7.50),
		price("gemini-3.8-flash", 0.75, 0.075, 3.75),
		from2027(price("gemini-3.8-flash", 1.50, 0.15, 7.50)),
		price("gemini-3.6-flash", 0.75, 0.075, 3.75),
		from2027(price("gemini-3.6-flash", 1.50, 0.15, 7.50)),
		price("gemini-3.5-flash-lite", 0.30, 0.03, 2.50),
		pro,
		price("gemini-3.1-flash-lite", 0.25, 0.025, 1.50),
		price("gemini-3-flash-preview", 0.50, 0.05, 3),
		price("gemini-2.5-flash-lite", 0.10, 0.01, 0.40),
	}
}
