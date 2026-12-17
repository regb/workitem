// Package pricing turns token counts into amounts: what a model request
// costs by the token. Its prices are wi's own representation, whatever
// catalog they were read from (see modelsdev). It knows nothing of accounts:
// whether an amount is a cost or an estimate is for readers to say.
package pricing

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/regb/workitem/internal/model"
)

// Table finds prices. It is immutable, so it may be shared.
type Table struct {
	// prices has each model's prices, the latest first.
	prices map[tableKey][]model.ModelPrice
}

type tableKey struct{ provider, model string }

// NewTable makes a table of prices.
func NewTable(prices []model.ModelPrice) *Table {
	t := &Table{prices: map[tableKey][]model.ModelPrice{}}
	for _, price := range prices {
		key := tableKey{price.Provider, price.Model}
		t.prices[key] = append(t.prices[key], price)
	}
	for _, versions := range t.prices {
		slices.SortStableFunc(versions, func(a, b model.ModelPrice) int { return b.EffectiveFrom.Compare(a.EffectiveFrom) })
	}
	return t
}

// formerProviders are providers that usage was recorded under before
// accounts named who bills, with the ones that bill it now.
var formerProviders = map[string]string{"codex": "chatgpt", "openai": "openai-api"}

// Find is the price of a provider's model at a time.
func (t *Table) Find(provider, name string, at time.Time) (model.ModelPrice, bool) {
	if now := formerProviders[provider]; now != "" {
		provider = now
	}
	for _, candidate := range candidates(name) {
		for _, price := range t.prices[tableKey{provider, candidate}] {
			if !price.EffectiveFrom.After(at) {
				return price, true
			}
		}
	}
	return model.ModelPrice{}, false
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

// maxVersions bounds the history of one model's price.
const maxVersions = 50

// Update is a price history brought up to a catalog read at a time. A price
// that differs from the model's last one applies from that time, so that
// earlier usage keeps its price. A model without any gets it for all time:
// nothing better is known of its past. One the catalog no longer has keeps
// its prices.
func Update(history, catalog []model.ModelPrice, at time.Time) []model.ModelPrice {
	versions := map[tableKey][]model.ModelPrice{}
	for _, price := range history {
		key := tableKey{price.Provider, price.Model}
		versions[key] = append(versions[key], price)
	}
	for _, price := range catalog {
		key := tableKey{price.Provider, price.Model}
		known := versions[key]
		price.EffectiveFrom = time.Time{}
		if len(known) > 0 {
			last := slices.MaxFunc(known, func(a, b model.ModelPrice) int { return a.EffectiveFrom.Compare(b.EffectiveFrom) })
			if samePrice(last, price) {
				continue
			}
			price.EffectiveFrom = at.UTC()
			// After the last one, even if the clock went back.
			if !price.EffectiveFrom.After(last.EffectiveFrom) {
				price.EffectiveFrom = last.EffectiveFrom.Add(time.Nanosecond)
			}
		}
		known = append(known, price)
		slices.SortFunc(known, func(a, b model.ModelPrice) int { return a.EffectiveFrom.Compare(b.EffectiveFrom) })
		if extra := len(known) - maxVersions; extra > 0 {
			known = slices.Clone(known[extra:])
			known[0].EffectiveFrom = time.Time{}
		}
		versions[key] = known
	}
	out := []model.ModelPrice{}
	for _, known := range versions {
		out = append(out, known...)
	}
	Sort(out)
	return out
}

func samePrice(a, b model.ModelPrice) bool {
	return a.Rates == b.Rates && a.WebSearch == b.WebSearch && slices.Equal(a.Tiers, b.Tiers)
}

// Sort orders prices by provider, model and time.
func Sort(prices []model.ModelPrice) {
	slices.SortFunc(prices, func(a, b model.ModelPrice) int {
		return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Model, b.Model), a.EffectiveFrom.Compare(b.EffectiveFrom))
	})
}

const (
	// maxPrice bounds a price, in USD per million tokens or thousand
	// searches: what is above is a mistake.
	maxPrice = 10_000
	maxTiers = 8
)

// Validate checks one price.
func Validate(p model.ModelPrice) error {
	for _, name := range []string{p.Provider, p.Model} {
		if name == "" || len(name) > 200 || strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
			return fmt.Errorf("a model price needs a provider and a model of at most 200 characters without spaces")
		}
	}
	if len(p.Tiers) > maxTiers {
		return fmt.Errorf("%s/%s has more than %d tiers", p.Provider, p.Model, maxTiers)
	}
	rates := []model.TokenRates{p.Rates}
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
		if math.IsNaN(v) || v < 0 || v > maxPrice {
			return fmt.Errorf("%s/%s: a price is between 0 and %d USD", p.Provider, p.Model, maxPrice)
		}
	}
	return nil
}
