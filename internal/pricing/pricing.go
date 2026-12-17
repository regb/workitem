// Package pricing turns token counts into amounts: what a model request
// costs by the token, from a built-in price table and the operator's own
// prices. It knows nothing of accounts: whether an amount is a cost or an
// estimate is for readers to say.
package pricing

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/regb/workitem/internal/model"
)

// Find is the price of a provider's model at a time: the operator's when one
// matches, else the built-in table's. Among several matches the most
// specific model wins, then the latest in effect.
func Find(overrides []model.ModelPrice, provider, name string, at time.Time) (model.ModelPrice, bool) {
	for _, table := range [][]model.ModelPrice{overrides, builtin} {
		for _, candidate := range candidates(name) {
			if price, ok := find(table, provider, candidate, at); ok {
				return price, true
			}
		}
	}
	return model.ModelPrice{}, false
}

func find(table []model.ModelPrice, provider, name string, at time.Time) (model.ModelPrice, bool) {
	var best model.ModelPrice
	found := false
	for _, price := range table {
		if price.Provider != provider || !matches(price.Model, name) || price.EffectiveFrom.After(at) {
			continue
		}
		if !found || len(price.Model) > len(best.Model) || len(price.Model) == len(best.Model) && price.EffectiveFrom.After(best.EffectiveFrom) {
			best, found = price, true
		}
	}
	return best, found
}

// matches reports whether a pattern names a model: exactly, or by prefix
// when it ends with "*".
func matches(pattern, name string) bool {
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(name, prefix)
	}
	return pattern == name
}

var (
	contextSuffix = regexp.MustCompile(`\[[^\]]*\]$`)
	dateSuffix    = regexp.MustCompile(`-20\d{2}-?\d{2}-?\d{2}$`)
	effortSuffix  = regexp.MustCompile(`-(minimal|low|medium|high|xhigh|max)$`)
)

// candidates are a model's names to look for, the exact one first: harnesses
// add a context window ("[1m]"), a release date or an effort level to it.
func candidates(name string) []string {
	out := []string{name}
	for _, suffix := range []*regexp.Regexp{contextSuffix, dateSuffix, effortSuffix} {
		last := out[len(out)-1]
		if shorter := suffix.ReplaceAllString(last, ""); shorter != last && shorter != "" {
			out = append(out, shorter)
		}
	}
	return out
}

// Cost is what counters cost at a price, in billionths of a dollar. A tier
// depends on the size of one request's prompt: counters that sum several
// requests are priced by their average.
func Cost(price model.ModelPrice, c model.TokenCounters) int64 {
	prompt := c.Input + c.CacheRead + c.CacheWrite
	if c.Requests > 1 {
		prompt /= c.Requests
	}
	rates := price.Rates
	above := int64(-1)
	for _, tier := range price.Tiers {
		if prompt > tier.AboveInputTokens && tier.AboveInputTokens > above {
			rates, above = tier.Rates, tier.AboveInputTokens
		}
	}
	// A dollar per million tokens is a thousand billionths per token.
	total := 1000 * (float64(c.Input)*rates.Input + float64(c.CacheRead)*rates.CacheRead +
		float64(c.CacheWrite-c.CacheWriteLong)*rates.CacheWrite + float64(c.CacheWriteLong)*rates.CacheWriteLong +
		float64(c.Output)*rates.Output)
	total += float64(c.WebSearches) * price.WebSearch * 1e6
	if total >= math.MaxInt64/2 {
		return math.MaxInt64 / 2
	}
	return int64(math.Round(total))
}

// MaxPrices bounds the operator's prices.
const MaxPrices = 1000

// Validate checks the operator's prices.
func Validate(prices []model.ModelPrice) error {
	if len(prices) > MaxPrices {
		return fmt.Errorf("at most %d model prices", MaxPrices)
	}
	seen := map[string]bool{}
	for _, p := range prices {
		for _, name := range []string{p.Provider, p.Model} {
			if name == "" || len(name) > 200 || strings.ContainsAny(name, " \t\r\n\x00") {
				return fmt.Errorf("a model price needs a provider and a model of at most 200 characters without spaces")
			}
		}
		if at := strings.IndexByte(p.Model, '*'); at >= 0 && at != len(p.Model)-1 {
			return fmt.Errorf("model %q: \"*\" may only end a model name", p.Model)
		}
		key := p.Provider + "\x00" + p.Model + "\x00" + p.EffectiveFrom.UTC().Format(time.RFC3339Nano)
		if seen[key] {
			return fmt.Errorf("%s/%s has two prices from the same time", p.Provider, p.Model)
		}
		seen[key] = true
		rates := []model.TokenRates{p.Rates}
		if len(p.Tiers) > 8 {
			return fmt.Errorf("%s/%s has more than 8 tiers", p.Provider, p.Model)
		}
		for _, tier := range p.Tiers {
			if tier.AboveInputTokens <= 0 {
				return fmt.Errorf("%s/%s: a tier starts above a number of input tokens", p.Provider, p.Model)
			}
			rates = append(rates, tier.Rates)
		}
		values := []float64{p.WebSearch}
		for _, r := range rates {
			values = append(values, r.Input, r.CacheRead, r.CacheWrite, r.CacheWriteLong, r.Output)
		}
		for _, v := range values {
			if math.IsNaN(v) || v < 0 || v > 100_000 {
				return fmt.Errorf("%s/%s: a price is between 0 and 100000 USD", p.Provider, p.Model)
			}
		}
	}
	return nil
}

// Builtin is the table this build carries, for display.
func Builtin() []model.ModelPrice { return slices.Clone(builtin) }
