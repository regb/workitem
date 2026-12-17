package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// tokenUsageCommands are the wi usage commands about tokens. Any other, and
// none, is the usage plugin's, about subscriptions' quotas.
var tokenUsageCommands = []string{"item", "stats", "prices", "rebuild"}

func rpcTokenUsage(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	switch args[0] {
	case "item":
		return rpcUsageItem(ctx, args[1:], cfg, jsonOut)
	case "stats":
		return rpcUsageStats(ctx, args[1:], cfg, jsonOut)
	case "prices":
		return rpcUsagePrices(ctx, args[1:], cfg, jsonOut)
	}
	fs := newFlagSet("usage rebuild", cfg.Stderr)
	var items repeatFlag
	fs.Var(&items, "item", "item selector")
	if err := rpcParse(fs, args[1:]); err != nil {
		return err
	}
	request := &v1.RebuildTokenUsageRequest{}
	for _, selector := range append(slices.Clone([]string(items)), fs.Args()...) {
		id, err := rpcSelect(ctx, cfg, selector)
		if err != nil {
			return err
		}
		request.ItemIds = append(request.ItemIds, id)
	}
	value, err := cfg.API.TokenUsage.RebuildTokenUsage(ctx, rpcRequest(cfg, request))
	if err != nil {
		return err
	}
	job, err := rpcWaitJob(ctx, cfg, value.Msg.Job, jsonOut)
	if err != nil {
		return err
	}
	if jsonOut {
		return rpcEmit(cfg, true, &v1.RebuildTokenUsageResponse{Job: job})
	}
	for _, warning := range job.Warnings {
		fmt.Fprintln(cfg.Stderr, "Warning:", warning)
	}
	result := job.GetTokenUsage()
	fmt.Fprintf(cfg.Stdout, "Counted %d requests in %d files of %d items.\n", result.GetRequests(), result.GetFiles(), result.GetItems())
	return nil
}

// usageDimensionNames are the names --by takes.
var usageDimensionNames = []struct {
	name      string
	dimension v1.UsageDimension
}{
	{"day", v1.UsageDimension_USAGE_DIMENSION_DAY},
	{"week", v1.UsageDimension_USAGE_DIMENSION_WEEK},
	{"month", v1.UsageDimension_USAGE_DIMENSION_MONTH},
	{"repository", v1.UsageDimension_USAGE_DIMENSION_REPOSITORY},
	{"item", v1.UsageDimension_USAGE_DIMENSION_ITEM},
	{"harness", v1.UsageDimension_USAGE_DIMENSION_HARNESS},
	{"provider", v1.UsageDimension_USAGE_DIMENSION_PROVIDER},
	{"account", v1.UsageDimension_USAGE_DIMENSION_ACCOUNT},
	{"profile", v1.UsageDimension_USAGE_DIMENSION_AGENT_PROFILE},
	{"placement", v1.UsageDimension_USAGE_DIMENSION_PLACEMENT_PROFILE},
	{"model", v1.UsageDimension_USAGE_DIMENSION_MODEL},
	{"kind", v1.UsageDimension_USAGE_DIMENSION_KIND},
}

func parseUsageDimensions(value string) ([]v1.UsageDimension, error) {
	out := []v1.UsageDimension{}
	for _, name := range strings.Split(value, ",") {
		name = strings.TrimSpace(name)
		found := false
		names := []string{}
		for _, known := range usageDimensionNames {
			names = append(names, known.name)
			if known.name == name {
				out, found = append(out, known.dimension), true
			}
		}
		if !found {
			return nil, usageErr{fmt.Errorf("--by %q: use %s", name, strings.Join(names, ", "))}
		}
	}
	return out, nil
}

func usageDimensionName(dimension v1.UsageDimension) string {
	for _, known := range usageDimensionNames {
		if known.dimension == dimension {
			return known.name
		}
	}
	return dimension.String()
}

func rpcUsageItem(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("usage item", cfg.Stderr)
	selected := fs.String("item", "", "item selector")
	by := fs.String("by", "model", "dimensions")
	tree := fs.Bool("tree", false, "list delegations")
	zone := fs.String("time-zone", "", "time zone")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	groups, err := parseUsageDimensions(*by)
	if err != nil {
		return err
	}
	selector, err := itemSelectorFromFlag(fs, *selected)
	if err != nil {
		return usageErr{err}
	}
	id, err := rpcSelect(ctx, cfg, selector)
	if err != nil {
		return err
	}
	value, err := cfg.API.TokenUsage.GetItemTokenUsage(ctx, rpcRequest(cfg, &v1.GetItemTokenUsageRequest{ItemId: id, GroupBy: groups, IncludeDelegations: *tree, TimeZone: *zone}))
	if err != nil {
		return err
	}
	if jsonOut {
		return rpcEmit(cfg, true, value.Msg)
	}
	return renderItemTokenUsage(cfg.Stdout, id, groups, value.Msg)
}

func rpcUsageStats(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	fs := newFlagSet("usage stats", cfg.Stderr)
	by := fs.String("by", "day", "dimensions")
	since := fs.String("since", "30d", "start")
	until := fs.String("until", "", "end")
	repo := fs.String("repo", "", "repository")
	account := fs.String("account", "", "account")
	provider := fs.String("provider", "", "provider")
	harness := fs.String("harness", "", "harness")
	modelName := fs.String("model", "", "model")
	profile := fs.String("profile", "", "agent profile")
	placement := fs.String("place", "", "placement profile")
	state := fs.String("state", "", "item state")
	delegations := fs.Bool("include-delegations", false, "add the items' delegations")
	top := fs.Uint("top", 0, "rows")
	order := fs.String("sort", "", "keys, amount or tokens")
	zone := fs.String("time-zone", "", "time zone")
	var items repeatFlag
	fs.Var(&items, "item", "item selector")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErr{errors.New("usage stats accepts flags only")}
	}
	groups, err := parseUsageDimensions(*by)
	if err != nil {
		return err
	}
	location := time.Local
	if *zone != "" {
		if location, err = time.LoadLocation(*zone); err != nil {
			return usageErr{fmt.Errorf("--time-zone %q: use an IANA name such as Europe/Zurich", *zone)}
		}
	}
	filter := &v1.UsageFilter{Account: *account, Provider: *provider, Harness: *harness, Model: *modelName, AgentProfile: *profile, PlacementProfile: *placement, IncludeDelegations: *delegations}
	now := time.Now()
	for _, bound := range []struct {
		flag, value string
		to          **timestamppb.Timestamp
	}{{"--since", *since, &filter.Since}, {"--until", *until, &filter.Until}} {
		at, err := parseUsageTime(now, bound.value, location)
		if err != nil {
			return usageErr{fmt.Errorf("%s %w", bound.flag, err)}
		}
		if !at.IsZero() {
			*bound.to = timestamppb.New(at)
		}
	}
	orders := map[string]v1.UsageOrder{"": 0, "keys": v1.UsageOrder_USAGE_ORDER_KEYS, "amount": v1.UsageOrder_USAGE_ORDER_AMOUNT, "tokens": v1.UsageOrder_USAGE_ORDER_TOKENS}
	sorting, ok := orders[*order]
	if !ok {
		return usageErr{fmt.Errorf("--sort %q: use keys, amount or tokens", *order)}
	}
	if *top > 1_000_000 {
		return usageErr{errors.New("--top is at most 1000000")}
	}
	// The most expensive rows, unless asked otherwise.
	if *top > 0 && *order == "" {
		sorting = v1.UsageOrder_USAGE_ORDER_AMOUNT
	}
	if *repo != "" {
		if filter.RepositoryId, err = rpcRepository(ctx, cfg, *repo); err != nil {
			return err
		}
	}
	for _, selector := range items {
		id, err := rpcSelect(ctx, cfg, selector)
		if err != nil {
			return err
		}
		filter.ItemIds = append(filter.ItemIds, id)
	}
	states := map[string]v1.ItemState{"backlog": v1.ItemState_ITEM_STATE_BACKLOG, "active": v1.ItemState_ITEM_STATE_ACTIVE, "closed": v1.ItemState_ITEM_STATE_CLOSED}
	if *state != "" {
		value, ok := states[*state]
		if !ok {
			return usageErr{fmt.Errorf("--state %q: use backlog, active or closed", *state)}
		}
		filter.ItemStates = []v1.ItemState{value}
	}
	value, err := cfg.API.TokenUsage.QueryTokenUsage(ctx, rpcRequest(cfg, &v1.QueryTokenUsageRequest{Filter: filter, GroupBy: groups, Order: sorting, Limit: uint32(*top), TimeZone: *zone}))
	if err != nil {
		return err
	}
	if jsonOut {
		return rpcEmit(cfg, true, value.Msg)
	}
	return renderUsageStats(cfg.Stdout, groups, value.Msg)
}

// parseUsageTime reads a past time: the start of the day some days or weeks
// ago (30d, 4w), a duration ago (12h), a date, or "all" for no bound.
func parseUsageTime(now time.Time, value string, zone *time.Location) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "all" {
		return time.Time{}, nil
	}
	for suffix, days := range map[string]int{"d": 1, "w": 7} {
		if count, ok := strings.CutSuffix(value, suffix); ok {
			if n, err := strconv.Atoi(count); err == nil && n >= 0 && n <= 36500 {
				day := now.In(zone).AddDate(0, 0, -n*days)
				return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, zone), nil
			}
		}
	}
	if duration, err := time.ParseDuration(value); err == nil && duration > 0 {
		return now.Add(-duration), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02 15:04", time.DateOnly} {
		if at, err := time.ParseInLocation(layout, value, zone); err == nil {
			return at, nil
		}
	}
	return time.Time{}, fmt.Errorf("%q: use days or weeks such as 30d or 4w, a duration such as 12h, a date such as 2026-10-20, or all", value)
}

const usagePricesUsage = "usage: wi usage prices [list] | wi usage prices set PROVIDER/MODEL --input USD --output USD [--cache-read USD] [--cache-write USD] [--cache-write-long USD] [--from DATE] | wi usage prices unset PROVIDER/MODEL [--from DATE]"

func rpcUsagePrices(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	action := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	fs := newFlagSet("usage prices "+action, cfg.Stderr)
	rates := map[string]*string{}
	for _, name := range []string{"input", "output", "cache-read", "cache-write", "cache-write-long"} {
		rates[name] = fs.String(name, "", "USD per million tokens")
	}
	from := fs.String("from", "", "first day of the price")
	if err := rpcParse(fs, args); err != nil {
		return err
	}
	set := action == "set"
	given := false
	for _, rate := range rates {
		given = given || *rate != ""
	}
	switch {
	case action == "list" && fs.NArg() == 0 && !given && *from == "":
	case set && fs.NArg() == 1 && *rates["input"] != "" && *rates["output"] != "":
	case action == "unset" && fs.NArg() == 1 && !given:
	default:
		return usageErr{errors.New(usagePricesUsage)}
	}
	listed, err := cfg.API.TokenUsage.ListModelPrices(ctx, rpcRequest(cfg, &v1.ListModelPricesRequest{}))
	if err != nil {
		return err
	}
	if action == "list" {
		if jsonOut {
			return rpcEmit(cfg, true, listed.Msg)
		}
		return renderModelPrices(cfg.Stdout, listed.Msg)
	}
	provider, name, ok := strings.Cut(fs.Arg(0), "/")
	if !ok || provider == "" || name == "" {
		return usageErr{errors.New("name the price PROVIDER/MODEL, such as claude/claude-opus-5-5")}
	}
	price := &v1.ModelPrice{Provider: provider, Model: name}
	if *from != "" {
		at, err := time.ParseInLocation(time.DateOnly, *from, time.Local)
		if err != nil {
			return usageErr{fmt.Errorf("--from %q: use a date such as 2026-10-20", *from)}
		}
		price.EffectiveFrom = timestamppb.New(at)
	}
	if set {
		parsed := map[string]float64{}
		for name, rate := range rates {
			if *rate == "" {
				continue
			}
			value, err := strconv.ParseFloat(strings.TrimPrefix(*rate, "$"), 64)
			if err != nil || value < 0 {
				return usageErr{fmt.Errorf("--%s %q: use USD per million tokens, such as 2.50", name, *rate)}
			}
			parsed[name] = value
		}
		// A cache price not given is the price without a cache, never zero.
		for _, fallback := range [][2]string{{"cache-read", "input"}, {"cache-write", "input"}, {"cache-write-long", "cache-write"}} {
			if _, ok := parsed[fallback[0]]; !ok {
				parsed[fallback[0]] = parsed[fallback[1]]
			}
		}
		price.Rates = &v1.TokenRates{Input: parsed["input"], Output: parsed["output"], CacheRead: parsed["cache-read"], CacheWrite: parsed["cache-write"], CacheWriteLong: parsed["cache-write-long"]}
	}
	before := len(listed.Msg.Prices)
	prices := slices.DeleteFunc(listed.Msg.Prices, func(p *v1.ModelPrice) bool {
		return p.Provider == price.Provider && p.Model == price.Model && p.EffectiveFrom.AsTime().Equal(price.EffectiveFrom.AsTime())
	})
	if set {
		prices = append(prices, price)
	} else if len(prices) == before {
		return fmt.Errorf("no price of yours for %s; see wi usage prices", fs.Arg(0))
	}
	saved, err := cfg.API.TokenUsage.PutModelPrices(ctx, rpcRequest(cfg, &v1.PutModelPricesRequest{Prices: prices, ExpectedRevision: listed.Msg.Revision}))
	if err != nil {
		return err
	}
	if jsonOut {
		return rpcEmit(cfg, true, saved.Msg)
	}
	fmt.Fprintln(cfg.Stdout, "Saved. New usage is counted at this price; wi usage rebuild prices the rest again.")
	return nil
}

// tokenCount writes a number of tokens with three digits at most.
func tokenCount(n int64) string {
	value, unit := float64(n), ""
	for _, next := range []string{"k", "M", "G", "T"} {
		if value < 999.5 {
			break
		}
		value, unit = value/1000, next
	}
	switch {
	case unit == "" || value >= 99.95:
		return strconv.FormatFloat(value, 'f', 0, 64) + unit
	case value >= 9.995:
		return strings.TrimSuffix(strconv.FormatFloat(value, 'f', 1, 64), ".0") + unit
	}
	return strings.TrimSuffix(strings.TrimSuffix(strconv.FormatFloat(value, 'f', 2, 64), "0"), ".0") + unit
}

func dollars(microUSD int64) string {
	if microUSD > 0 && microUSD < 5_000 {
		return "<$0.01"
	}
	return fmt.Sprintf("$%.2f", float64(microUSD)/1e6)
}

// usageAmount is the cost of usage, with ≈ when it is partly or all an
// estimate, "" when nothing of it has a price.
func usageAmount(u *v1.TokenUsage) string {
	amount, estimated := u.GetAmountMicroUsd(), u.GetEstimatedMicroUsd()
	switch {
	case amount == 0 && u.GetUnpricedTokens() > 0:
		return ""
	case estimated == 0:
		return dollars(amount)
	case estimated >= amount:
		return "≈ " + dollars(amount)
	}
	return fmt.Sprintf("≈ %s (of which cost %s)", dollars(amount), dollars(amount-estimated))
}

// usageLine is an item's usage in one line, or "" without any.
func usageLine(usage *v1.ItemTokenUsage) string {
	own, delegated := usage.GetOwn(), usage.GetDelegated()
	partial := slices.ContainsFunc(usage.GetCoverage(), func(c *v1.UsageCoverage) bool {
		return c.Level != v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_COMPLETE
	})
	if own.GetRequests() == 0 && delegated.GetRequests() == 0 {
		if partial {
			return "not counted (see wi usage item)"
		}
		return ""
	}
	// What was written to a cache was sent in too.
	parts := []string{tokenCount(own.GetInputTokens()+own.GetCacheWriteTokens()) + " in", tokenCount(own.GetCacheReadTokens()) + " cached", tokenCount(own.GetOutputTokens()) + " out"}
	if amount := usageAmount(own); amount != "" {
		parts = append(parts, amount)
	}
	if own.GetUnpricedTokens() > 0 {
		parts = append(parts, tokenCount(own.GetUnpricedTokens())+" without a price")
	}
	line := strings.Join(parts, ", ")
	if delegated.GetRequests() > 0 {
		noun := "delegations"
		if usage.DelegationCount == 1 {
			noun = "delegation"
		}
		amount := usageAmount(delegated)
		if amount == "" {
			amount = tokenCount(usageTokens(delegated)) + " tokens"
		}
		line += fmt.Sprintf(" (+ %d %s %s)", usage.DelegationCount, noun, amount)
	}
	if partial {
		line += " [partial]"
	}
	return line
}

func usageTokens(u *v1.TokenUsage) int64 {
	return u.GetInputTokens() + u.GetCacheReadTokens() + u.GetCacheWriteTokens() + u.GetOutputTokens()
}

const usageColumns = "REQUESTS\tINPUT\tCACHE READ\tCACHE WRITE\tOUTPUT\tAMOUNT"

func usageCells(u *v1.TokenUsage) string {
	amount := usageAmount(u)
	if u.GetUnpricedTokens() > 0 {
		amount = strings.TrimSpace(amount + " +" + tokenCount(u.GetUnpricedTokens()) + " unpriced")
	}
	return fmt.Sprintf("%d\t%s\t%s\t%s\t%s\t%s", u.GetRequests(), tokenCount(u.GetInputTokens()), tokenCount(u.GetCacheReadTokens()), tokenCount(u.GetCacheWriteTokens()), tokenCount(u.GetOutputTokens()), amount)
}

func usageHeadings(groups []v1.UsageDimension) string {
	names := []string{}
	for _, group := range groups {
		names = append(names, strings.ToUpper(usageDimensionName(group)))
	}
	return strings.Join(names, "\t")
}

func usageKeyCells(keys []*v1.UsageKey) string {
	cells := []string{}
	for _, key := range keys {
		text := key.Value
		switch {
		case key.Dimension == v1.UsageDimension_USAGE_DIMENSION_ITEM && key.Label != "":
			text += "  " + usageTitle(key.Label)
		case key.Label != "":
			text = key.Label
		case text == "" && key.Dimension == v1.UsageDimension_USAGE_DIMENSION_ACCOUNT:
			text = "(own login)"
		case text == "":
			text = "(none)"
		case key.Dimension == v1.UsageDimension_USAGE_DIMENSION_MONTH:
			text = strings.TrimSuffix(text, "-01")
		}
		cells = append(cells, text)
	}
	return strings.Join(cells, "\t")
}

// usageTitle keeps a title from breaking a table's columns.
func usageTitle(title string) string {
	runes := []rune(strings.Join(strings.Fields(title), " "))
	if len(runes) > 50 {
		return string(runes[:49]) + "…"
	}
	return string(runes)
}

// totalRow is a row with its name in the first of the key columns.
func totalRow(w io.Writer, name string, columns int, usage *v1.TokenUsage) {
	fmt.Fprintf(w, "%s%s%s\n", name, strings.Repeat("\t", max(1, columns)), usageCells(usage))
}

func renderItemTokenUsage(w io.Writer, id string, groups []v1.UsageDimension, value *v1.GetItemTokenUsageResponse) error {
	usage := value.Usage
	table := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintf(table, "%s\t%s\n", usageHeadings(groups), usageColumns)
	for _, row := range value.Rows {
		fmt.Fprintf(table, "%s\t%s\n", usageKeyCells(row.Keys), usageCells(row.Usage))
	}
	totalRow(table, "Item", len(groups), usage.GetOwn())
	if usage.GetDelegationCount() > 0 {
		totalRow(table, fmt.Sprintf("Delegations (%d)", usage.DelegationCount), len(groups), usage.Delegated)
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if len(value.Delegations) > 0 {
		fmt.Fprintln(w)
		table = tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintf(table, "DELEGATION\t%s\tWITH ITS OWN\n", usageColumns)
		children := map[string][]*v1.DelegationUsage{}
		listed := map[string]bool{}
		for _, d := range value.Delegations {
			listed[d.ItemId] = true
		}
		for _, d := range value.Delegations {
			owner := d.OwnerItemId
			// The delegation between may be hidden.
			if !listed[owner] {
				owner = id
			}
			children[owner] = append(children[owner], d)
		}
		var list func(owner, indent string)
		list = func(owner, indent string) {
			for _, d := range children[owner] {
				total := ""
				if d.Delegated.GetRequests() > 0 {
					total = "+ " + cmp.Or(usageAmount(d.Delegated), tokenCount(usageTokens(d.Delegated))+" tokens")
				}
				fmt.Fprintf(table, "%s%s  %s\t%s\t%s\n", indent, d.ItemId, usageTitle(d.Title), usageCells(d.Own), total)
				list(d.ItemId, indent+"  ")
			}
		}
		list(id, "")
		if err := table.Flush(); err != nil {
			return err
		}
	}
	if value.HiddenDelegations > 0 {
		fmt.Fprintf(w, "Delegations you may not view: %d; the totals include them.\n", value.HiddenDelegations)
	}
	renderUsageNotes(w, []*v1.TokenUsage{usage.GetOwn(), usage.GetDelegated()}, usage.GetCoverage())
	return nil
}

func renderUsageStats(w io.Writer, groups []v1.UsageDimension, value *v1.QueryTokenUsageResponse) error {
	if value.Total.GetRequests() == 0 {
		fmt.Fprintln(w, "No token usage counted.")
		renderUsageNotes(w, nil, value.Coverage)
		return nil
	}
	table := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintf(table, "%s\t%s\n", usageHeadings(groups), usageColumns)
	for _, row := range value.Rows {
		fmt.Fprintf(table, "%s\t%s\n", usageKeyCells(row.Keys), usageCells(row.Usage))
	}
	name := "Total"
	if hidden := int(value.RowCount) - len(value.Rows); hidden > 0 {
		name = fmt.Sprintf("Total (with %d more)", hidden)
	}
	totalRow(table, name, len(groups), value.Total)
	if err := table.Flush(); err != nil {
		return err
	}
	renderUsageNotes(w, []*v1.TokenUsage{value.Total}, value.Coverage)
	return nil
}

// renderUsageNotes says what the amounts are and what the counts leave out.
func renderUsageNotes(w io.Writer, usages []*v1.TokenUsage, coverage []*v1.UsageCoverage) {
	notes := []string{}
	if slices.ContainsFunc(usages, func(u *v1.TokenUsage) bool { return u.GetEstimatedMicroUsd() > 0 }) {
		notes = append(notes, "≈ estimates what the tokens would have cost at API prices; a subscription does not bill them.")
	}
	if slices.ContainsFunc(usages, func(u *v1.TokenUsage) bool { return u.GetUnpricedTokens() > 0 }) {
		notes = append(notes, "Unpriced tokens are of models without a known price; see wi usage prices.")
	}
	for _, c := range coverage {
		level := map[v1.UsageCoverageLevel]string{v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_PARTIAL: "partly counted", v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_NONE: "not counted"}[c.Level]
		if level != "" {
			notes = append(notes, fmt.Sprintf("%s is %s: %s.", c.Harness, level, strings.TrimSuffix(strings.Join(c.Notes, "; "), ".")))
		}
	}
	if len(notes) > 0 {
		fmt.Fprintf(w, "\n%s\n", strings.Join(notes, "\n"))
	}
}

func renderModelPrices(w io.Writer, value *v1.ListModelPricesResponse) error {
	table := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(table, "MODEL\tFROM\tINPUT\tCACHE READ\tCACHE WRITE\tLONG WRITE\tOUTPUT\tSET BY")
	rate := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	row := func(name, from, by string, r *v1.TokenRates) {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", name, from, rate(r.GetInput()), rate(r.GetCacheRead()), rate(r.GetCacheWrite()), rate(r.GetCacheWriteLong()), rate(r.GetOutput()), by)
	}
	for _, list := range []struct {
		by     string
		prices []*v1.ModelPrice
	}{{"you", value.Prices}, {"wi", value.BuiltinPrices}} {
		for _, p := range list.prices {
			from := ""
			if p.EffectiveFrom != nil {
				from = p.EffectiveFrom.AsTime().Local().Format(time.DateOnly)
			}
			row(p.Provider+"/"+p.Model, from, list.by, p.Rates)
			for _, tier := range p.Tiers {
				row("  above "+tokenCount(tier.AboveTokens)+" in", "", list.by, tier.Rates)
			}
		}
	}
	if err := table.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(w, "\nUSD per million tokens. wi's prices were read on %s from:\n", value.BuiltinDate)
	for _, source := range value.BuiltinSources {
		fmt.Fprintln(w, " ", source)
	}
	return nil
}
