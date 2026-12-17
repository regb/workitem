package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/pricing"
	bolt "go.etcd.io/bbolt"
)

// ItemUsage is an item's own token usage over all time.
type ItemUsage struct {
	Rows []ItemUsageRow
	// First and Last are the times of its first and last requests.
	First, Last time.Time
	// Sources says, per harness that worked on the item, what its files did
	// not tell.
	Sources []ItemUsageSource
}

// ItemUsageRow is an item's usage of one model through one harness, billed to
// one account.
type ItemUsageRow struct {
	model.UsageDimensions
	Counters model.TokenCounters
}

// ItemUsageSource is one harness's part of an item's usage.
type ItemUsageSource struct {
	Harness string
	// Missing counts requests the harness recorded without their tokens.
	Missing int64
	// Uncounted says some of its conversation predates the ledger and was
	// not counted since.
	Uncounted bool
}

// ItemTokenUsage reads the usage of items, by ID. An item without any is
// there too, empty.
func (d *Database) ItemTokenUsage(ids []string) (map[string]ItemUsage, error) {
	out := make(map[string]ItemUsage, len(ids))
	err := d.db.View(func(tx *bolt.Tx) error {
		for _, id := range ids {
			usage, err := itemTokenUsageTx(tx, id)
			if err != nil {
				return err
			}
			out[id] = usage
		}
		return nil
	})
	return out, err
}

func itemTokenUsageTx(tx *bolt.Tx, id string) (ItemUsage, error) {
	var usage ItemUsage
	var item usageItem
	if _, err := readProjectionTx(tx, UsageItemsProjection, id, &item); err != nil {
		return usage, err
	}
	usage.First, usage.Last = item.First, item.Last
	for _, row := range item.Rows {
		usage.Rows = append(usage.Rows, ItemUsageRow{UsageDimensions: model.UsageDimensions{Harness: row.Harness, Provider: row.Provider, Account: row.Account, Model: row.Model}, Counters: row.Counters})
	}
	slices.SortStableFunc(usage.Rows, func(a, b ItemUsageRow) int { return compareCounters(b.Counters, a.Counters) })
	harnesses := map[string]ItemUsageSource{}
	note := func(harness string, missing int64, uncounted bool) {
		if harness == "" {
			return
		}
		h := harnesses[harness]
		h.Harness, h.Missing, h.Uncounted = harness, h.Missing+missing, h.Uncounted || uncounted
		harnesses[harness] = h
	}
	counted := map[string]bool{}
	if sources := tx.Bucket(bucketProjections).Bucket([]byte(UsageSourcesProjection)); sources != nil {
		prefix := []byte(itemSourcePrefix(id))
		cursor := sources.Cursor()
		for key, value := cursor.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, value = cursor.Next() {
			var source usageSource
			if err := json.Unmarshal(value, &source); err != nil {
				return usage, fmt.Errorf("decode usage source: %w", err)
			}
			counted[string(key)] = true
			// Calls outside conversations are no part of their coverage.
			if string(key) != invocationSource(id) {
				note(source.Harness, source.Missing, source.Uncounted > 0)
			}
		}
	}
	// A conversation imported before the ledger existed, and not since.
	var manifest conversationManifest
	if found, err := readProjectionTx(tx, ManifestProjection, id, &manifest); err != nil {
		return usage, err
	} else if found && manifest.PrimaryConversation != nil {
		source := itemSourcePrefix(id) + manifest.PrimaryConversation.NativeLocator()
		if !counted[source] && tx.Bucket(bucketSourceOffsets).Get([]byte(source)) != nil {
			note(manifest.PrimaryConversation.Driver, 0, true)
		}
	}
	for _, harness := range slices.Sorted(maps.Keys(harnesses)) {
		usage.Sources = append(usage.Sources, harnesses[harness])
	}
	return usage, nil
}

// Dimensions usage can be grouped by, besides the ones of
// model.UsageDimensions.
const (
	UsageByDay        = "day"
	UsageByWeek       = "week"
	UsageByMonth      = "month"
	UsageByItem       = "item"
	UsageByRepository = "repository"
	UsageByHarness    = "harness"
	UsageByProvider   = "provider"
	UsageByAccount    = "account"
	UsageByProfile    = "profile"
	UsageByPlacement  = "placement"
	UsageByModel      = "model"
	UsageByKind       = "kind"
)

// TokenUsageQuery selects and groups token usage. An empty filter field
// matches everything.
type TokenUsageQuery struct {
	// Since and Until bound the time, until excluded, to the hour.
	Since, Until time.Time
	// Items limits the usage to those items when ByItems is set. Without it
	// the query covers the installation, deleted items included.
	ByItems bool
	Items   []string
	model.UsageDimensions
	// OwnLogin limits the usage to what no account paid for.
	OwnLogin bool
	GroupBy  []string
	// Zone is the time zone of days, weeks and months.
	Zone *time.Location
	// Cost says of a row whether its amount is a cost, rather than an
	// estimate of what a subscription's use would cost.
	Cost func(model.UsageDimensions) bool
}

// TokenUsageRow is the usage of one group.
type TokenUsageRow struct {
	// Keys are the group's values, in the order of the query's GroupBy. A
	// day, week or month is its first day, as YYYY-MM-DD.
	Keys     []string
	Counters model.TokenCounters
	// EstimateNanoUSD is the part of the amount that is an estimate.
	EstimateNanoUSD int64
}

// QueryTokenUsage adds up the usage a query selects, in one row per group,
// in the order of their keys.
func (d *Database) QueryTokenUsage(q TokenUsageQuery) ([]TokenUsageRow, error) {
	zone := q.Zone
	if zone == nil {
		zone = time.Local
	}
	byItem := q.ByItems || slices.Contains(q.GroupBy, UsageByItem)
	rows := map[string]*TokenUsageRow{}
	add := func(item string, bucket usageBucket) error {
		// A day's usage is dated at its middle, so that it stays in its day
		// in the zones around the one it was collapsed in.
		at := time.Unix(bucket.Start, 0)
		if bucket.Grain == usageDay {
			at = at.Add(12 * time.Hour)
		}
		if !q.Since.IsZero() && at.Before(q.Since.Truncate(time.Hour)) || !q.Until.IsZero() && !at.Before(q.Until) || !q.matches(bucket.UsageDimensions) {
			return nil
		}
		keys := make([]string, len(q.GroupBy))
		for i, dimension := range q.GroupBy {
			value, err := usageGroup(dimension, item, bucket.UsageDimensions, at.In(zone))
			if err != nil {
				return err
			}
			keys[i] = value
		}
		key := strings.Join(keys, "\x00")
		row := rows[key]
		if row == nil {
			row = &TokenUsageRow{Keys: keys}
			rows[key] = row
		}
		row.Counters.Add(bucket.Counters)
		if q.Cost == nil || !q.Cost(bucket.UsageDimensions) {
			estimate := model.TokenCounters{CostNanoUSD: row.EstimateNanoUSD}
			estimate.Add(model.TokenCounters{CostNanoUSD: bucket.Counters.CostNanoUSD})
			row.EstimateNanoUSD = estimate.CostNanoUSD
		}
		return nil
	}
	err := d.db.View(func(tx *bolt.Tx) error {
		if !byItem {
			return eachSeriesBucket(tx, q.Since, func(bucket usageBucket) error { return add("", bucket) })
		}
		if q.ByItems && len(q.Items) <= 64 {
			for _, id := range q.Items {
				if err := eachUsageBucket(tx, itemSourcePrefix(id), func(_ []byte, bucket usageBucket) error { return add(id, bucket) }); err != nil {
					return err
				}
			}
			return nil
		}
		wanted := map[string]bool{}
		for _, id := range q.Items {
			wanted[id] = true
		}
		return eachUsageBucket(tx, "items/", func(key []byte, bucket usageBucket) error {
			id, _, _ := strings.Cut(strings.TrimPrefix(string(key), "items/"), "/")
			if q.ByItems && !wanted[id] {
				return nil
			}
			return add(id, bucket)
		})
	})
	if err != nil {
		return nil, err
	}
	out := make([]TokenUsageRow, 0, len(rows))
	for _, key := range slices.Sorted(maps.Keys(rows)) {
		out = append(out, *rows[key])
	}
	return out, nil
}

// eachSeriesBucket visits the installation's buckets from the day before a
// time on.
func eachSeriesBucket(tx *bolt.Tx, since time.Time, visit func(usageBucket) error) error {
	series := tx.Bucket(bucketProjections).Bucket([]byte(UsageSeriesProjection))
	if series == nil {
		return nil
	}
	from := []byte{}
	if !since.IsZero() {
		from = fmt.Appendf(nil, "%012d", max(0, since.Add(-25*time.Hour).Unix()))
	}
	cursor := series.Cursor()
	for key, value := cursor.Seek(from); key != nil; key, value = cursor.Next() {
		var bucket usageBucket
		if err := json.Unmarshal(value, &bucket); err != nil {
			return fmt.Errorf("decode usage bucket: %w", err)
		}
		if err := visit(bucket); err != nil {
			return err
		}
	}
	return nil
}

func (q TokenUsageQuery) matches(d model.UsageDimensions) bool {
	for _, pair := range [][2]string{{q.Repository, d.Repository}, {q.Harness, d.Harness}, {q.Provider, d.Provider}, {q.Account, d.Account}, {q.Profile, d.Profile}, {q.Placement, d.Placement}, {q.Model, d.Model}, {q.Kind, d.Kind}} {
		if pair[0] != "" && pair[0] != pair[1] {
			return false
		}
	}
	return !q.OwnLogin || d.Account == ""
}

func usageGroup(dimension, item string, d model.UsageDimensions, at time.Time) (string, error) {
	day := func(t time.Time) string { return t.Format(time.DateOnly) }
	switch dimension {
	case UsageByDay:
		return day(at), nil
	case UsageByWeek:
		// Weeks begin on Monday.
		return day(at.AddDate(0, 0, -(int(at.Weekday())+6)%7)), nil
	case UsageByMonth:
		return day(at.AddDate(0, 0, 1-at.Day())), nil
	case UsageByItem:
		return item, nil
	case UsageByRepository:
		return d.Repository, nil
	case UsageByHarness:
		return d.Harness, nil
	case UsageByProvider:
		return d.Provider, nil
	case UsageByAccount:
		return d.Account, nil
	case UsageByProfile:
		return d.Profile, nil
	case UsageByPlacement:
		return d.Placement, nil
	case UsageByModel:
		return d.Model, nil
	case UsageByKind:
		return d.Kind, nil
	}
	return "", apperr.Invalidf("token usage cannot be grouped by %q", dimension)
}

// compareCounters orders usage by amount, then by tokens.
func compareCounters(a, b model.TokenCounters) int {
	if a.CostNanoUSD != b.CostNanoUSD {
		if a.CostNanoUSD < b.CostNanoUSD {
			return -1
		}
		return 1
	}
	switch at, bt := a.Tokens(), b.Tokens(); {
	case at < bt:
		return -1
	case at > bt:
		return 1
	}
	return 0
}

// CompareUsage orders rows by amount, then by tokens.
func CompareUsage(a, b TokenUsageRow) int { return compareCounters(a.Counters, b.Counters) }

func readModelPricesTx(tx *bolt.Tx) (model.ModelPrices, error) {
	prices := model.ModelPrices{Prices: []model.ModelPrice{}}
	_, err := readProjectionTx(tx, UsageMetaProjection, usagePricesKey, &prices)
	return prices, err
}

// ModelPrices are the operator's own prices.
func (d *Database) ModelPrices() (model.ModelPrices, error) {
	var prices model.ModelPrices
	err := d.db.View(func(tx *bolt.Tx) (err error) {
		prices, err = readModelPricesTx(tx)
		return err
	})
	return prices, err
}

// PutModelPrices replaces the operator's own prices. They price the usage
// counted from then on; a rebuild prices the rest.
func (s *Server) PutModelPrices(expectedRevision uint64, prices []model.ModelPrice) (model.ModelPrices, error) {
	if err := pricing.Validate(prices); err != nil {
		return model.ModelPrices{}, apperr.Invalidf("%s", err.Error())
	}
	s.domainMu.Lock()
	defer s.domainMu.Unlock()
	var result model.ModelPrices
	err := s.database.db.Update(func(tx *bolt.Tx) error {
		current, err := readModelPricesTx(tx)
		if err != nil {
			return err
		}
		if current.Revision != expectedRevision {
			return apperr.Stalef("the model prices changed since they were read; reload and try again")
		}
		result = model.ModelPrices{Revision: current.Revision + 1, Prices: append([]model.ModelPrice{}, prices...)}
		return putProjectionValue(tx, UsageMetaProjection, usagePricesKey, result)
	})
	if err != nil {
		return model.ModelPrices{}, err
	}
	return result, nil
}

// UsageSupport is what token usage a harness's driver says it reports.
func (s *Server) UsageSupport(ctx context.Context, harness string) driverprotocol.UsageSupport {
	return s.conversationDecoders[harness].usageSupport(ctx)
}
