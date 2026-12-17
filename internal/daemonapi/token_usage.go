package daemonapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	driver "github.com/regb/workitem/agentdriver/protocol"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/pricing"
)

// usageDimensions are the ledger's names of the API's dimensions.
var usageDimensions = map[v1.UsageDimension]string{
	v1.UsageDimension_USAGE_DIMENSION_DAY:               coordinator.UsageByDay,
	v1.UsageDimension_USAGE_DIMENSION_WEEK:              coordinator.UsageByWeek,
	v1.UsageDimension_USAGE_DIMENSION_MONTH:             coordinator.UsageByMonth,
	v1.UsageDimension_USAGE_DIMENSION_REPOSITORY:        coordinator.UsageByRepository,
	v1.UsageDimension_USAGE_DIMENSION_ITEM:              coordinator.UsageByItem,
	v1.UsageDimension_USAGE_DIMENSION_HARNESS:           coordinator.UsageByHarness,
	v1.UsageDimension_USAGE_DIMENSION_PROVIDER:          coordinator.UsageByProvider,
	v1.UsageDimension_USAGE_DIMENSION_ACCOUNT:           coordinator.UsageByAccount,
	v1.UsageDimension_USAGE_DIMENSION_AGENT_PROFILE:     coordinator.UsageByProfile,
	v1.UsageDimension_USAGE_DIMENSION_PLACEMENT_PROFILE: coordinator.UsageByPlacement,
	v1.UsageDimension_USAGE_DIMENSION_MODEL:             coordinator.UsageByModel,
	v1.UsageDimension_USAGE_DIMENSION_KIND:              coordinator.UsageByKind,
}

// maxUsageDimensions bounds what one query groups by.
const maxUsageDimensions = 4

// isCost reports whether usage's amount is what it cost: that of an API key
// account. A subscription's, and that of a harness's own login, which may be
// either, is an estimate.
func isCost(d model.UsageDimensions) bool {
	return d.Account != "" && agentdriver.IsMetered(d.Provider)
}

// tokenUsage is usage as the API says it.
func tokenUsage(c model.TokenCounters, estimateNanoUSD int64) *v1.TokenUsage {
	micro := func(nano int64) int64 { return nano/1000 + (nano%1000+500)/1000 }
	return &v1.TokenUsage{
		InputTokens: c.Input, CacheReadTokens: c.CacheRead, CacheWriteTokens: c.CacheWrite, CacheWriteLongTokens: c.CacheWriteLong,
		OutputTokens: c.Output, ReasoningTokens: c.Reasoning, Requests: c.Requests, WebSearches: c.WebSearches,
		AmountMicroUsd: micro(c.CostNanoUSD), EstimatedMicroUsd: micro(estimateNanoUSD), UnpricedTokens: c.UnpricedTokens, NativeCostMicroUsd: c.NativeCostMicroUSD,
	}
}

// usageSum adds up usage, with the part of its amount that is an estimate.
type usageSum struct {
	counters model.TokenCounters
	// estimate uses only the amount.
	estimate model.TokenCounters
}

func (s *usageSum) add(counters model.TokenCounters, estimateNanoUSD int64) {
	s.counters.Add(counters)
	s.estimate.Add(model.TokenCounters{CostNanoUSD: estimateNanoUSD})
}
func (s *usageSum) addSum(other usageSum) { s.add(other.counters, other.estimate.CostNanoUSD) }
func (s usageSum) api() *v1.TokenUsage    { return tokenUsage(s.counters, s.estimate.CostNanoUSD) }

func ownUsage(usage coordinator.ItemUsage) usageSum {
	var sum usageSum
	for _, row := range usage.Rows {
		estimate := row.Counters.CostNanoUSD
		if isCost(row.UsageDimensions) {
			estimate = 0
		}
		sum.add(row.Counters, estimate)
	}
	return sum
}

// usageTree is an item's usage with that of its delegations.
type usageTree struct {
	// delegations has owners before the items they own.
	delegations []model.Manifest
	usage       map[string]coordinator.ItemUsage
	own         map[string]usageSum
	// delegated is what each item's delegations used, theirs included.
	delegated map[string]usageSum
}

// delegationsOf lists the items delegated by one, and by those, by who owns
// them now, with owners first.
func delegationsOf(manifests []model.Manifest, itemID string) []model.Manifest {
	children := map[string][]model.Manifest{}
	for _, m := range manifests {
		if owner := model.PrincipalItem(m.Owner); owner != "" {
			children[owner] = append(children[owner], m)
		}
	}
	seen := map[string]bool{itemID: true}
	out := []model.Manifest{}
	for at, owner := -1, itemID; ; owner = out[at].ID {
		for _, m := range children[owner] {
			if !seen[m.ID] {
				seen[m.ID] = true
				out = append(out, m)
			}
		}
		if at++; at == len(out) {
			return out
		}
	}
}

func (s *Server) usageTree(ctx context.Context, itemID string) (usageTree, error) {
	manifests, err := s.Local.ListManifests(ctx)
	if err != nil {
		return usageTree{}, err
	}
	tree := usageTree{delegations: delegationsOf(manifests, itemID), own: map[string]usageSum{}, delegated: map[string]usageSum{}}
	ids := []string{itemID}
	for _, m := range tree.delegations {
		ids = append(ids, m.ID)
	}
	if tree.usage, err = s.Core.Database().ItemTokenUsage(ids); err != nil {
		return usageTree{}, err
	}
	for id, usage := range tree.usage {
		tree.own[id] = ownUsage(usage)
	}
	for _, m := range slices.Backward(tree.delegations) {
		owner := model.PrincipalItem(m.Owner)
		sum := tree.delegated[owner]
		sum.addSum(tree.own[m.ID])
		sum.addSum(tree.delegated[m.ID])
		tree.delegated[owner] = sum
	}
	return tree, nil
}

func (s *Server) itemTokenUsage(ctx context.Context, itemID string, tree usageTree) *v1.ItemTokenUsage {
	return &v1.ItemTokenUsage{
		Own: tree.own[itemID].api(), Delegated: tree.delegated[itemID].api(), DelegationCount: uint32(len(tree.delegations)),
		Coverage:    s.usageCoverage(ctx, slices.Collect(maps.Values(tree.usage)), ""),
		FirstUsedAt: stamp(tree.usage[itemID].First), LastUsedAt: stamp(tree.usage[itemID].Last),
	}
}

// usageCoverage says, per harness that worked on items, what their counts
// leave out.
func (s *Server) usageCoverage(ctx context.Context, items []coordinator.ItemUsage, harness string) []*v1.UsageCoverage {
	type gap struct{ missing, uncounted int64 }
	gaps := map[string]gap{}
	for _, item := range items {
		for _, source := range item.Sources {
			if harness != "" && source.Harness != harness {
				continue
			}
			g := gaps[source.Harness]
			g.missing += source.Missing
			if source.Uncounted {
				g.uncounted++
			}
			gaps[source.Harness] = g
		}
	}
	out := []*v1.UsageCoverage{}
	for _, name := range slices.Sorted(maps.Keys(gaps)) {
		support := s.Core.UsageSupport(ctx, name)
		row := &v1.UsageCoverage{Harness: name, Level: v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_NONE, Notes: []string{}}
		switch support.Coverage {
		case driver.UsageCoverageComplete:
			row.Level = v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_COMPLETE
		case driver.UsageCoveragePartial:
			row.Level = v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_PARTIAL
		}
		if support.Note != "" {
			row.Notes = append(row.Notes, support.Note)
		}
		if support.Coverage == driver.UsageCoverageNone && support.Note == "" {
			row.Notes = append(row.Notes, "the driver reports no token usage")
		}
		g := gaps[name]
		if g.missing > 0 {
			row.Notes = append(row.Notes, fmt.Sprintf("%d known %s left no token counts", g.missing, oneOrMany(g.missing, "request", "requests")))
		}
		if g.uncounted > 0 {
			row.Notes = append(row.Notes, fmt.Sprintf("%d %s usage from before wi counted it, or that it has not read; wi usage rebuild counts it", g.uncounted, oneOrMany(g.uncounted, "item has", "items have")))
		}
		if len(row.Notes) > 0 && row.Level == v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_COMPLETE {
			row.Level = v1.UsageCoverageLevel_USAGE_COVERAGE_LEVEL_PARTIAL
		}
		out = append(out, row)
	}
	return out
}

func oneOrMany(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// usageZone is the time zone a request asks for, with its name.
func usageZone(name string) (*time.Location, string, error) {
	if name == "" {
		return time.Local, localZoneName(), nil
	}
	zone, err := time.LoadLocation(name)
	if err != nil || name == "Local" {
		return nil, "", invalid(fmt.Sprintf("unknown time zone %q", name))
	}
	return zone, name, nil
}

// localZoneName is the IANA name of the daemon's zone where the system tells
// it, else its abbreviation.
func localZoneName() string {
	if name := time.Local.String(); name != "Local" {
		return name
	}
	if target, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(filepath.ToSlash(target), "/zoneinfo/"); ok {
			return name
		}
	}
	name, _ := time.Now().Zone()
	return name
}

func (s *Server) usageGroups(ctx context.Context, dimensions []v1.UsageDimension, oneItem bool) ([]string, error) {
	if len(dimensions) > maxUsageDimensions {
		return nil, invalid(fmt.Sprintf("group_by takes at most %d dimensions", maxUsageDimensions))
	}
	out := []string{}
	for _, dimension := range dimensions {
		name := usageDimensions[dimension]
		if name == "" {
			return nil, invalid("unknown usage dimension")
		}
		if slices.Contains(out, name) {
			return nil, invalid("group_by names " + name + " twice")
		}
		if oneItem && (name == coordinator.UsageByItem || name == coordinator.UsageByRepository) {
			return nil, invalid("one item's usage is not grouped by " + name)
		}
		if name == coordinator.UsageByAccount {
			if err := s.requireUsageAccounts(ctx); err != nil {
				return nil, err
			}
		}
		out = append(out, name)
	}
	return out, nil
}

// requireUsageAccounts keeps account names to who may read accounts.
func (s *Server) requireUsageAccounts(ctx context.Context) error {
	if !s.installationAdmin(caller(ctx).principal) {
		return connect.NewError(connect.CodePermissionDenied, errors.New("accounts are the installation admin's to read; ask by provider"))
	}
	return nil
}

func (s *Server) GetItemTokenUsage(ctx context.Context, req *connect.Request[v1.GetItemTokenUsageRequest]) (*connect.Response[v1.GetItemTokenUsageResponse], error) {
	r := req.Msg
	if _, err := s.canonical(ctx, r.ItemId, 0); err != nil {
		return nil, rpcError(err)
	}
	groups, err := s.usageGroups(ctx, r.GroupBy, true)
	if err != nil {
		return nil, err
	}
	zone, _, err := usageZone(r.TimeZone)
	if err != nil {
		return nil, err
	}
	tree, err := s.usageTree(ctx, r.ItemId)
	if err != nil {
		return nil, rpcError(err)
	}
	out := &v1.GetItemTokenUsageResponse{Usage: s.itemTokenUsage(ctx, r.ItemId, tree), Rows: []*v1.UsageRow{}, Delegations: []*v1.DelegationUsage{}}
	if len(groups) > 0 {
		rows, err := s.Core.Database().QueryTokenUsage(coordinator.TokenUsageQuery{ByItems: true, Items: []string{r.ItemId}, GroupBy: groups, Zone: zone, Cost: isCost})
		if err != nil {
			return nil, rpcError(err)
		}
		orderUsage(rows, r.GroupBy, v1.UsageOrder_USAGE_ORDER_UNSPECIFIED)
		for _, row := range rows {
			out.Rows = append(out.Rows, usageRow(row, r.GroupBy, nil))
		}
	}
	if !r.IncludeDelegations {
		return response(out, nil)
	}
	visible, err := s.visibleTo(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range tree.delegations {
		if !visible(m) {
			out.HiddenDelegations++
			continue
		}
		out.Delegations = append(out.Delegations, &v1.DelegationUsage{ItemId: m.ID, Title: m.Title, OwnerItemId: model.PrincipalItem(m.Owner), Own: tree.own[m.ID].api(), Delegated: tree.delegated[m.ID].api()})
	}
	return response(out, nil)
}

// orderUsage sorts rows that are in the order of their keys.
func orderUsage(rows []coordinator.TokenUsageRow, groups []v1.UsageDimension, order v1.UsageOrder) {
	if order == v1.UsageOrder_USAGE_ORDER_UNSPECIFIED {
		order = v1.UsageOrder_USAGE_ORDER_AMOUNT
		if len(groups) > 0 && groups[0] <= v1.UsageDimension_USAGE_DIMENSION_MONTH {
			order = v1.UsageOrder_USAGE_ORDER_KEYS
		}
	}
	switch order {
	case v1.UsageOrder_USAGE_ORDER_AMOUNT:
		slices.SortStableFunc(rows, func(a, b coordinator.TokenUsageRow) int { return coordinator.CompareUsage(b, a) })
	case v1.UsageOrder_USAGE_ORDER_TOKENS:
		slices.SortStableFunc(rows, func(a, b coordinator.TokenUsageRow) int {
			return cmp.Compare(b.Counters.Tokens(), a.Counters.Tokens())
		})
	}
}

func usageRow(row coordinator.TokenUsageRow, groups []v1.UsageDimension, label func(v1.UsageDimension, string) string) *v1.UsageRow {
	out := &v1.UsageRow{Usage: tokenUsage(row.Counters, row.EstimateNanoUSD), Keys: []*v1.UsageKey{}}
	for i, dimension := range groups {
		key := &v1.UsageKey{Dimension: dimension, Value: row.Keys[i]}
		if label != nil {
			key.Label = label(dimension, key.Value)
		}
		out.Keys = append(out.Keys, key)
	}
	return out
}

func (s *Server) QueryTokenUsage(ctx context.Context, req *connect.Request[v1.QueryTokenUsageRequest]) (*connect.Response[v1.QueryTokenUsageResponse], error) {
	r := req.Msg
	filter := r.Filter
	if filter == nil {
		filter = &v1.UsageFilter{}
	}
	groups, err := s.usageGroups(ctx, r.GroupBy, false)
	if err != nil {
		return nil, err
	}
	if _, known := v1.UsageOrder_name[int32(r.Order)]; !known {
		return nil, invalid("unknown usage order")
	}
	zone, zoneName, err := usageZone(r.TimeZone)
	if err != nil {
		return nil, err
	}
	if filter.Account != "" {
		if err := s.requireUsageAccounts(ctx); err != nil {
			return nil, err
		}
	}
	q := coordinator.TokenUsageQuery{
		GroupBy: groups, Zone: zone, Cost: isCost,
		UsageDimensions: model.UsageDimensions{Repository: filter.RepositoryId, Harness: filter.Harness, Provider: filter.Provider, Account: filter.Account, Profile: filter.AgentProfile, Placement: filter.PlacementProfile, Model: filter.Model},
	}
	if filter.Since != nil {
		q.Since = filter.Since.AsTime()
	}
	if filter.Until != nil {
		q.Until = filter.Until.AsTime()
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until) {
		return nil, invalid("since must be before until")
	}
	manifests, err := s.Local.ListManifests(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	selected, byItems, err := s.usageItems(ctx, filter, manifests)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(selected))
	for _, m := range selected {
		ids = append(ids, m.ID)
	}
	q.ByItems, q.Items = byItems, ids
	rows, err := s.Core.Database().QueryTokenUsage(q)
	if err != nil {
		return nil, rpcError(err)
	}
	orderUsage(rows, r.GroupBy, r.Order)
	var total usageSum
	for _, row := range rows {
		total.add(row.Counters, row.EstimateNanoUSD)
	}
	items, err := s.Core.Database().ItemTokenUsage(ids)
	if err != nil {
		return nil, rpcError(err)
	}
	out := &v1.QueryTokenUsageResponse{Rows: []*v1.UsageRow{}, Total: total.api(), RowCount: uint32(len(rows)), TimeZone: zoneName, Coverage: s.usageCoverage(ctx, slices.Collect(maps.Values(items)), filter.Harness)}
	if len(groups) == 0 {
		out.RowCount = 0
		return response(out, nil)
	}
	if r.Limit > 0 && len(rows) > int(r.Limit) {
		rows = rows[:r.Limit]
	}
	titles, repositories := map[string]string{}, map[string]string{}
	for _, m := range manifests {
		titles[m.ID] = m.Title
		repositories[model.RepositoryKey(m.Repository)] = m.Repository.Name
	}
	for _, row := range rows {
		out.Rows = append(out.Rows, usageRow(row, r.GroupBy, func(dimension v1.UsageDimension, value string) string {
			switch dimension {
			case v1.UsageDimension_USAGE_DIMENSION_ITEM:
				return titles[value]
			case v1.UsageDimension_USAGE_DIMENSION_REPOSITORY:
				return repositories[value]
			}
			return ""
		}))
	}
	return response(out, nil)
}

// usageItems are the items a query covers, and whether it is limited to
// them: not for the installation admin without a filter on items, whose
// query covers deleted ones too. An item's agent gets its item and what it
// delegated, not what else it was granted to view.
func (s *Server) usageItems(ctx context.Context, filter *v1.UsageFilter, manifests []model.Manifest) ([]model.Manifest, bool, error) {
	byItems := false
	keep := func(match func(model.Manifest) bool) {
		byItems = true
		manifests = slices.DeleteFunc(slices.Clone(manifests), func(m model.Manifest) bool { return !match(m) })
	}
	all := manifests
	withDelegations := func(ids []string) map[string]bool {
		set := map[string]bool{}
		for _, id := range ids {
			set[id] = true
			for _, m := range delegationsOf(all, id) {
				set[m.ID] = true
			}
		}
		return set
	}
	switch who := caller(ctx).principal; {
	case s.installationAdmin(who):
	case who.item():
		own := withDelegations([]string{who.itemID})
		keep(func(m model.Manifest) bool { return own[m.ID] })
	default:
		visible, err := s.visibleTo(ctx)
		if err != nil {
			return nil, false, err
		}
		keep(visible)
	}
	if len(filter.ItemIds) > 0 {
		wanted := map[string]bool{}
		for _, id := range filter.ItemIds {
			if !model.ValidID(id) {
				return nil, false, invalid("valid item_ids are required")
			}
			if !slices.ContainsFunc(manifests, func(m model.Manifest) bool { return m.ID == id }) {
				return nil, false, connect.NewError(connect.CodeNotFound, fmt.Errorf("no item %s whose usage you may query", id))
			}
			wanted[id] = true
		}
		if filter.IncludeDelegations {
			wanted = withDelegations(filter.ItemIds)
		}
		keep(func(m model.Manifest) bool { return wanted[m.ID] })
	} else if filter.IncludeDelegations {
		return nil, false, invalid("include_delegations needs item_ids")
	}
	if filter.Owner != "" {
		if !model.ValidPrincipal(filter.Owner) {
			return nil, false, invalid("owner must be user:NAME or item:ID")
		}
		keep(func(m model.Manifest) bool { return m.OwnerPrincipal() == filter.Owner })
	}
	if len(filter.ItemStates) > 0 {
		for _, state := range filter.ItemStates {
			if state < 1 || state > 3 {
				return nil, false, invalid("unknown item state")
			}
		}
		keep(func(m model.Manifest) bool { return allowedState(filter.ItemStates, m, false) })
	}
	return manifests, byItems, nil
}

func modelPrices(prices []model.ModelPrice) []*v1.ModelPrice {
	rates := func(r model.TokenRates) *v1.TokenRates {
		return &v1.TokenRates{Input: r.Input, CacheRead: r.CacheRead, CacheWrite: r.CacheWrite, CacheWriteLong: r.CacheWriteLong, Output: r.Output}
	}
	out := []*v1.ModelPrice{}
	for _, p := range prices {
		price := &v1.ModelPrice{Provider: p.Provider, Model: p.Model, EffectiveFrom: stamp(p.EffectiveFrom), Rates: rates(p.Rates), WebSearch: p.WebSearch}
		for _, tier := range p.Tiers {
			price.Tiers = append(price.Tiers, &v1.PriceTier{AboveTokens: tier.AboveInputTokens, Rates: rates(tier.Rates)})
		}
		out = append(out, price)
	}
	return out
}

func (s *Server) ListModelPrices(ctx context.Context, _ *connect.Request[v1.ListModelPricesRequest]) (*connect.Response[v1.ListModelPricesResponse], error) {
	own, err := s.Core.Database().ModelPrices()
	if err != nil {
		return nil, rpcError(err)
	}
	return response(&v1.ListModelPricesResponse{Prices: modelPrices(own.Prices), Revision: own.Revision, BuiltinPrices: modelPrices(pricing.Builtin()), BuiltinDate: pricing.TableDate, BuiltinSources: slices.Clone(pricing.Sources)}, nil)
}

func (s *Server) PutModelPrices(ctx context.Context, req *connect.Request[v1.PutModelPricesRequest]) (*connect.Response[v1.PutModelPricesResponse], error) {
	if !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("changing model prices is the installation admin's"))
	}
	rates := func(r *v1.TokenRates) model.TokenRates {
		return model.TokenRates{Input: r.GetInput(), CacheRead: r.GetCacheRead(), CacheWrite: r.GetCacheWrite(), CacheWriteLong: r.GetCacheWriteLong(), Output: r.GetOutput()}
	}
	prices := []model.ModelPrice{}
	for _, p := range req.Msg.Prices {
		if p.Rates == nil {
			return nil, invalid("a model price needs rates")
		}
		price := model.ModelPrice{Provider: p.Provider, Model: p.Model, Rates: rates(p.Rates), WebSearch: p.WebSearch}
		if p.EffectiveFrom != nil {
			price.EffectiveFrom = p.EffectiveFrom.AsTime()
		}
		for _, tier := range p.Tiers {
			price.Tiers = append(price.Tiers, model.PriceTier{AboveInputTokens: tier.AboveTokens, Rates: rates(tier.Rates)})
		}
		prices = append(prices, price)
	}
	saved, err := s.Core.PutModelPrices(req.Msg.ExpectedRevision, prices)
	return response(&v1.PutModelPricesResponse{Prices: modelPrices(saved.Prices), Revision: saved.Revision}, err)
}

// rebuildUsageJob counts the whole installation's usage: its job is the
// admin's to see.
const rebuildUsageJob = "rebuild_token_usage"

func (s *Server) RebuildTokenUsage(ctx context.Context, req *connect.Request[v1.RebuildTokenUsageRequest]) (*connect.Response[v1.RebuildTokenUsageResponse], error) {
	if !s.installationAdmin(caller(ctx).principal) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("counting token usage again is the installation admin's"))
	}
	items := slices.Compact(slices.Sorted(slices.Values(req.Msg.ItemIds)))
	for _, id := range items {
		if !model.ValidID(id) {
			return nil, invalid("valid item_ids are required")
		}
		if _, err := s.canonical(ctx, id, 0); err != nil {
			return nil, rpcError(err)
		}
	}
	job := s.startJobKey(ctx, rebuildUsageJob, rebuildUsageJob+":"+strings.Join(items, ","), "", "", func(ctx context.Context, j *jobRun) error {
		var shown time.Time
		report, err := s.Core.RebuildTokenUsage(ctx, items, func(done, total int) {
			if time.Since(shown) >= time.Second {
				shown = time.Now()
				j.phase(fmt.Sprintf("counted %d of %d items", done, total))
			}
		})
		j.change(func(job *v1.Job) {
			job.Warnings = append(job.Warnings, boundedWarnings(report.Warnings)...)
			if err == nil {
				job.Result = &v1.Job_TokenUsage{TokenUsage: &v1.TokenUsageRebuildResult{Items: uint32(report.Items), Files: uint32(report.Files), Requests: report.Requests}}
			}
		})
		return err
	})
	return response(&v1.RebuildTokenUsageResponse{Job: job}, nil)
}

// boundedWarnings keeps a job's record small.
func boundedWarnings(warnings []string) []string {
	const most = 50
	if len(warnings) <= most {
		return warnings
	}
	return append(slices.Clone(warnings[:most]), fmt.Sprintf("and %d more", len(warnings)-most))
}

// shownTokenUsage is an item's usage for GetItem. Failing to read it does
// not keep the item from being read.
func (s *Server) shownTokenUsage(ctx context.Context, itemID string) *v1.ItemTokenUsage {
	tree, err := s.usageTree(ctx, itemID)
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "wi: read the token usage of %s: %v\n", itemID, err)
		}
		return nil
	}
	return s.itemTokenUsage(ctx, itemID, tree)
}
