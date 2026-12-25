package coordinator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/pricing"
	bolt "go.etcd.io/bbolt"
)

// The token usage ledger. It holds numbers and names, never content, and
// only aggregates: no request is kept on its own, but the last few of each
// source, to recognize lines that repeat one. Its records outlive the
// conversations they were counted from.
const (
	// UsageSourcesProjection holds, per file usage is read from, what is
	// needed to count its next lines once.
	UsageSourcesProjection = "usage_sources"
	// UsageBucketsProjection holds each source's contribution, by time and
	// dimensions, so that it can be replaced when the file is read again.
	UsageBucketsProjection = "usage_buckets"
	// UsageItemsProjection holds each item's all-time totals.
	UsageItemsProjection = "usage_items"
	// UsageSeriesProjection holds the installation's totals by time and
	// dimensions. Deleting an item leaves them.
	UsageSeriesProjection = "usage_series"
	// UsageRuntimesProjection holds the profile, account and placement of
	// each item's last runtimes.
	UsageRuntimesProjection = "usage_runtimes"
	// UsageMetaProjection holds the ledger's own state and the synced prices.
	UsageMetaProjection = "usage_meta"

	usageLedgerKey = "ledger"
	usagePricesKey = "model_prices"
	// formerPricesKey held prices the operator had set.
	formerPricesKey = "prices"
)

const (
	// usageKeys is how many requests a source remembers. Lines repeating a
	// request follow each other: over 30,000 requests of real Claude
	// transcripts, no other request came between them.
	usageKeys = 16
	// usageHours is how long usage is kept by the hour; older usage is kept
	// by the day, in the operator's time zone.
	usageHours = 35 * 24 * time.Hour
	// usageClosed is how long a closed item keeps its usage by time.
	usageClosed = 90 * 24 * time.Hour
	// usageSpans is how many runtimes an item remembers.
	usageSpans = 32
	// maxRequestTokens bounds what one record may claim.
	maxRequestTokens = int64(1e12)
)

// Grains of a bucket.
const (
	usageHour = "h"
	usageDay  = "d"
	// usageTotal is a closed item's bucket: all of a source's usage of the
	// same dimensions, dated at the source's last use.
	usageTotal = "t"
)

// usageBucket is the usage of one set of dimensions in one hour or day.
type usageBucket struct {
	Start int64  `json:"start"`
	Grain string `json:"grain"`
	model.UsageDimensions
	Counters model.TokenCounters `json:"counters"`
}

// usageRequestKey is a request a source counted.
type usageRequestKey struct {
	Key   string `json:"key"`
	Start int64  `json:"start"`
	Grain string `json:"grain"`
	model.UsageDimensions
	Counted model.TokenCounters `json:"counted"`
}

// usageSource is what the ledger knows of one file.
type usageSource struct {
	ItemID  string `json:"item_id,omitempty"`
	Harness string `json:"harness"`
	// Start is where the file's own usage begins: what is before was copied
	// from the conversation it was forked from, and counted there.
	Start int64 `json:"start,omitempty"`
	// Covered is where counting stopped.
	Covered int64 `json:"covered"`
	// Uncounted is how much of the file was imported before wi counted
	// usage. A rebuild counts it.
	Uncounted int64 `json:"uncounted,omitempty"`
	// Collapsed is how much of the file is in total buckets, which are no
	// longer replaced.
	Collapsed int64 `json:"collapsed,omitempty"`
	// Provider and Model are the last ones named, for records without them.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// Precise is set once a record not marked as a fallback was seen.
	Precise bool `json:"precise,omitempty"`
	// Missing counts requests the file shows without their tokens.
	Missing int64             `json:"missing,omitempty"`
	Keys    []usageRequestKey `json:"keys,omitempty"`
	First   time.Time         `json:"first,omitzero"`
	Last    time.Time         `json:"last,omitzero"`
}

// usageItem is an item's totals, one row per harness, provider, account and
// model.
type usageItem struct {
	Rows  []usageItemRow `json:"rows"`
	First time.Time      `json:"first,omitzero"`
	Last  time.Time      `json:"last,omitzero"`
}

type usageItemRow struct {
	Harness  string              `json:"harness,omitempty"`
	Provider string              `json:"provider,omitempty"`
	Account  string              `json:"account,omitempty"`
	Model    string              `json:"model,omitempty"`
	Counters model.TokenCounters `json:"counters"`
}

// usageLedger is the ledger's own state.
type usageLedger struct {
	// DaysBefore is the time before which usage is kept by the day.
	DaysBefore int64 `json:"days_before,omitempty"`
	// Maintained is the day old usage was last collapsed.
	Maintained string `json:"maintained,omitempty"`
}

// usageSpan is a runtime's profile, account and placement, from its start
// to the next one's.
type usageSpan struct {
	RuntimeID string    `json:"runtime_id"`
	Start     time.Time `json:"start"`
	Profile   string    `json:"profile,omitempty"`
	Account   string    `json:"account,omitempty"`
	Placement string    `json:"placement,omitempty"`
}

// usageEntry is a usage record and where its line ends in the file.
type usageEntry struct {
	driverprotocol.UsageRecord
	End int64
}

// usageBatch is what an import read from one source.
type usageBatch struct {
	Source, ItemID, Harness string
	// Provider bills for the harness's own login.
	Provider string
	// Subagents says the file holds a subagent's requests.
	Subagents bool
	// Reset says the file was read from its beginning, so that the batch
	// replaces what the source contributed.
	Reset bool
	// Start, when set with Reset, is where the file's own usage begins.
	Start int64
	// Prior is how much of the file was imported before this batch, and
	// Covered how much is with it.
	Prior, Covered int64
	// Own says the calls used no item's account, as a title's.
	Own     bool
	Entries []usageEntry
}

// foldUsageTx counts a batch at prices. now dates records without a time, and loc is
// the zone old usage is grouped by day in.
func foldUsageTx(tx *bolt.Tx, b usageBatch, prices *pricing.Table, now time.Time, loc *time.Location) error {
	var source usageSource
	found, err := readProjectionTx(tx, UsageSourcesProjection, b.Source, &source)
	if err != nil {
		return err
	}
	changes := usageChanges{item: b.ItemID, source: b.Source}
	switch {
	case !found:
		source = usageSource{ItemID: b.ItemID, Harness: b.Harness, Start: b.Start}
		if !b.Reset {
			source.Uncounted = b.Prior
		}
	case b.Reset:
		if err := changes.removeSource(tx); err != nil {
			return err
		}
		source = usageSource{ItemID: source.ItemID, Harness: b.Harness, Start: max(source.Start, b.Start), Collapsed: source.Collapsed}
	}
	if source.ItemID != b.ItemID {
		return fmt.Errorf("usage source %s belongs to another item", b.Source)
	}
	var ledger usageLedger
	if _, err := readProjectionTx(tx, UsageMetaProjection, usageLedgerKey, &ledger); err != nil {
		return err
	}
	var attribution *usageAttribution
	for _, entry := range b.Entries {
		record := entry.UsageRecord
		if record.Kind == driverprotocol.UsageModel {
			source.Provider, source.Model = boundedName(record.Provider), boundedName(record.Model)
			continue
		}
		if entry.End <= max(source.Start, source.Collapsed) {
			continue
		}
		if attribution == nil {
			if attribution, err = readUsageAttribution(tx, b); err != nil {
				return err
			}
		}
		if !record.Fallback {
			source.Precise = true
		} else if source.Precise {
			continue
		}
		at := record.Timestamp.UTC()
		if at.Year() < 2020 || at.After(now.Add(24*time.Hour)) {
			if at = source.Last; at.IsZero() {
				at = now.UTC()
			}
		}
		key := record.Key
		if len(key) > 256 {
			sum := sha256.Sum256([]byte(key))
			key = hex.EncodeToString(sum[:])
		}
		known := -1
		if key != "" {
			known = slices.IndexFunc(source.Keys, func(k usageRequestKey) bool { return k.Key == key })
		}
		if record.Missing {
			if known < 0 {
				source.Missing++
				source.remember(usageRequestKey{Key: key, Start: at.Unix()})
			}
			continue
		}
		if record.Model == "" {
			record.Model = source.Model
			if record.Provider == "" {
				record.Provider = source.Provider
			}
		} else {
			source.Provider, source.Model = boundedName(record.Provider), boundedName(record.Model)
		}
		counters := recordCounters(record)
		if known < 0 {
			dims := attribution.dimensions(record, at)
			if b.Subagents && dims.Kind == driverprotocol.UsageRequest {
				dims.Kind = driverprotocol.UsageSubagent
			}
			start, grain := usageTime(at, ledger.DaysBefore, loc)
			request := usageRequestKey{Key: key, Start: start, Grain: grain, UsageDimensions: dims, Counted: priced(counters, prices, dims, at)}
			changes.add(start, grain, dims, request.Counted)
			source.remember(request)
			if source.First.IsZero() || at.Before(source.First) {
				source.First = at
			}
			if at.After(source.Last) {
				source.Last = at
			}
			continue
		}
		// The same request again: count what it adds to the values seen.
		request := &source.Keys[known]
		merged := request.Counted
		merged.Max(counters)
		merged = priced(merged, prices, request.UsageDimensions, at)
		more, less := merged, request.Counted
		more.Subtract(request.Counted)
		less.Subtract(merged)
		// Its hour may have been collapsed since.
		if request.Grain == usageHour {
			request.Start, request.Grain = usageTime(time.Unix(request.Start, 0), ledger.DaysBefore, loc)
		}
		changes.subtract(request.Start, request.Grain, request.UsageDimensions, less)
		changes.add(request.Start, request.Grain, request.UsageDimensions, more)
		request.Counted = merged
	}
	source.Covered = max(b.Covered, source.Start)
	changes.first, changes.last = source.First, source.Last
	if err := changes.apply(tx); err != nil {
		return err
	}
	return putProjectionValue(tx, UsageSourcesProjection, b.Source, source)
}

// remember keeps a request among the source's last ones.
func (s *usageSource) remember(request usageRequestKey) {
	if request.Key == "" {
		return
	}
	s.Keys = append(s.Keys, request)
	if extra := len(s.Keys) - usageKeys; extra > 0 {
		s.Keys = slices.Delete(s.Keys, 0, extra)
	}
}

// recordCounters makes counters of a record, within bounds and with its
// subsets inside what they are part of, whatever the driver says.
func recordCounters(r driverprotocol.UsageRecord) model.TokenCounters {
	bounded := func(v, most int64) int64 { return min(max(0, v), most) }
	c := model.TokenCounters{
		Input: bounded(r.Input, maxRequestTokens), CacheRead: bounded(r.CacheRead, maxRequestTokens),
		CacheWrite: bounded(r.CacheWrite, maxRequestTokens), Output: bounded(r.Output, maxRequestTokens),
		Requests: max(1, bounded(r.Requests, maxRequestTokens)), WebSearches: bounded(r.WebSearches, maxRequestTokens),
		NativeCostMicroUSD: bounded(r.NativeCostMicroUSD, maxRequestTokens),
	}
	c.CacheWriteLong = bounded(r.CacheWriteLong, c.CacheWrite)
	c.Reasoning = bounded(r.Reasoning, c.Output)
	return c
}

// priced sets the counters' amount: wi's price for the model, else the
// harness's own; tokens with neither are counted as unpriced.
func priced(c model.TokenCounters, prices *pricing.Table, dims model.UsageDimensions, at time.Time) model.TokenCounters {
	c.CostNanoUSD, c.UnpricedTokens = 0, 0
	if price, ok := prices.Find(dims.Provider, dims.Model, at); ok {
		c.CostNanoUSD = pricing.Cost(price, c)
	} else if c.NativeCostMicroUSD > 0 {
		c.CostNanoUSD = min(c.NativeCostMicroUSD, math.MaxInt64/1000) * 1000
	} else {
		c.UnpricedTokens = c.Tokens()
	}
	return c
}

// usageTime is the bucket of a time: its hour, or its day in loc when it is
// before the time usage is kept by the day.
func usageTime(at time.Time, daysBefore int64, loc *time.Location) (int64, string) {
	hour := at.Unix() - at.Unix()%3600
	if hour >= daysBefore {
		return hour, usageHour
	}
	return dayStart(at, loc).Unix(), usageDay
}

func dayStart(at time.Time, loc *time.Location) time.Time {
	y, m, d := at.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

// boundedName makes a name from native content safe to keep and show.
func boundedName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == '�' {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	if len(name) > 128 {
		name = strings.ToValidUTF8(name[:128], "")
	}
	return name
}

// usageAttribution says whose account and setup an item's requests used.
type usageAttribution struct {
	base     model.UsageDimensions
	spans    []usageSpan
	provider string
}

func readUsageAttribution(tx *bolt.Tx, b usageBatch) (*usageAttribution, error) {
	a := &usageAttribution{base: model.UsageDimensions{Harness: b.Harness}, provider: b.Provider}
	if b.ItemID == "" {
		return a, nil
	}
	var manifest model.Manifest
	if found, err := readProjectionTx(tx, ManifestProjection, b.ItemID, &manifest); err != nil || !found {
		return a, err
	}
	a.base.Repository = model.RepositoryKey(manifest.Repository)
	if b.Own {
		return a, nil
	}
	a.base.Placement = manifest.PlacementProfileName()
	profiles, err := readAgentProfilesTx(tx)
	if err != nil {
		return nil, err
	}
	a.base.Profile = manifest.Agent
	if a.base.Profile == "" {
		a.base.Profile = profiles.Default
	}
	if profile, ok := profiles.Find(a.base.Profile); ok && profile.Driver == b.Harness {
		a.base.Account = profile.Account
	}
	_, err = readProjectionTx(tx, UsageRuntimesProjection, b.ItemID, &a.spans)
	return a, err
}

// dimensions attributes a record to the runtime that ran at its time, or to
// the item's current setup when none is known to.
func (a *usageAttribution) dimensions(record driverprotocol.UsageRecord, at time.Time) model.UsageDimensions {
	dims := a.base
	for _, span := range slices.Backward(a.spans) {
		if !span.Start.After(at) {
			dims.Profile, dims.Account, dims.Placement = span.Profile, span.Account, span.Placement
			break
		}
	}
	dims.Model, dims.Kind = boundedName(record.Model), boundedName(record.Kind)
	// A harness that names the provider it used knows better than the
	// profile's account, which pays only for its own provider's models.
	used := boundedName(record.Provider)
	provider, _, _ := strings.Cut(dims.Account, "/")
	switch {
	case dims.Account != "" && (used == "" || used == provider):
		dims.Provider = provider
	case used != "":
		dims.Provider, dims.Account = used, ""
	default:
		dims.Provider = a.provider
	}
	return dims
}

// usageChanges adds up what a transaction changes, so that each record is
// written once.
type usageChanges struct {
	item, source string
	first, last  time.Time
	buckets      map[string]*usageChange
}

type usageChange struct {
	bucket     usageBucket
	more, less model.TokenCounters
}

// usageBucketKey orders buckets by time, then tells dimensions apart.
func usageBucketKey(start int64, grain string, dims model.UsageDimensions) string {
	encoded, _ := json.Marshal(dims)
	sum := sha256.Sum256(encoded)
	return fmt.Sprintf("%012d/%s/%x", start, grain, sum[:12])
}

func (c *usageChanges) at(start int64, grain string, dims model.UsageDimensions) *usageChange {
	key := usageBucketKey(start, grain, dims)
	if c.buckets == nil {
		c.buckets = map[string]*usageChange{}
	}
	change := c.buckets[key]
	if change == nil {
		change = &usageChange{bucket: usageBucket{Start: start, Grain: grain, UsageDimensions: dims}}
		c.buckets[key] = change
	}
	return change
}

func (c *usageChanges) add(start int64, grain string, dims model.UsageDimensions, counters model.TokenCounters) {
	c.at(start, grain, dims).more.Add(counters)
}

func (c *usageChanges) subtract(start int64, grain string, dims model.UsageDimensions, counters model.TokenCounters) {
	c.at(start, grain, dims).less.Add(counters)
}

// removeSource takes back what the source contributed, but for its total
// buckets.
func (c *usageChanges) removeSource(tx *bolt.Tx) error {
	return eachUsageBucket(tx, c.source, func(_ []byte, bucket usageBucket) error {
		if bucket.Grain != usageTotal {
			c.subtract(bucket.Start, bucket.Grain, bucket.UsageDimensions, bucket.Counters)
		}
		return nil
	})
}

// eachUsageBucket visits the buckets of a source, or of every source whose
// name begins with prefix when it ends with "/".
func eachUsageBucket(tx *bolt.Tx, prefix string, visit func(key []byte, bucket usageBucket) error) error {
	projection := tx.Bucket(bucketProjections).Bucket([]byte(UsageBucketsProjection))
	if projection == nil {
		return nil
	}
	if !strings.HasSuffix(prefix, "/") && prefix != "" {
		prefix += "\x00"
	}
	cursor := projection.Cursor()
	for key, value := cursor.Seek([]byte(prefix)); key != nil && bytes.HasPrefix(key, []byte(prefix)); key, value = cursor.Next() {
		var bucket usageBucket
		if err := json.Unmarshal(value, &bucket); err != nil {
			return fmt.Errorf("decode usage bucket: %w", err)
		}
		if err := visit(key, bucket); err != nil {
			return err
		}
	}
	return nil
}

// apply writes the changes to the source's buckets, the item's totals and
// the installation's series.
func (c *usageChanges) apply(tx *bolt.Tx) error {
	if len(c.buckets) == 0 {
		return nil
	}
	var item usageItem
	if c.item != "" {
		if _, err := readProjectionTx(tx, UsageItemsProjection, c.item, &item); err != nil {
			return err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(c.buckets)) {
		change := c.buckets[key]
		for projection, name := range map[string]string{UsageBucketsProjection: c.source + "\x00" + key, UsageSeriesProjection: key} {
			bucket := change.bucket
			if _, err := readProjectionTx(tx, projection, name, &bucket); err != nil {
				return err
			}
			if err := putUsageBucketTx(tx, projection, name, bucket, change.more, change.less); err != nil {
				return err
			}
		}
		item.change(change)
	}
	if c.item == "" {
		return nil
	}
	if !c.first.IsZero() && (item.First.IsZero() || c.first.Before(item.First)) {
		item.First = c.first
	}
	if c.last.After(item.Last) {
		item.Last = c.last
	}
	return putProjectionValue(tx, UsageItemsProjection, c.item, item)
}

// putUsageBucketTx writes a bucket with its change, or deletes it once empty.
func putUsageBucketTx(tx *bolt.Tx, projection, name string, bucket usageBucket, more, less model.TokenCounters) error {
	bucket.Counters.Add(more)
	bucket.Counters.Subtract(less)
	if bucket.Counters == (model.TokenCounters{}) {
		if records := tx.Bucket(bucketProjections).Bucket([]byte(projection)); records != nil {
			return records.Delete([]byte(name))
		}
		return nil
	}
	return putProjectionValue(tx, projection, name, bucket)
}

func (i *usageItem) change(change *usageChange) {
	d := change.bucket.UsageDimensions
	row := usageItemRow{Harness: d.Harness, Provider: d.Provider, Account: d.Account, Model: d.Model}
	at := slices.IndexFunc(i.Rows, func(r usageItemRow) bool {
		return r.Harness == row.Harness && r.Provider == row.Provider && r.Account == row.Account && r.Model == row.Model
	})
	if at < 0 {
		i.Rows = append(i.Rows, row)
		at = len(i.Rows) - 1
	}
	i.Rows[at].Counters.Add(change.more)
	i.Rows[at].Counters.Subtract(change.less)
	if i.Rows[at].Counters == (model.TokenCounters{}) {
		i.Rows = slices.Delete(i.Rows, at, at+1)
	}
}

// readProjectionTx reads one record of a projection.
func readProjectionTx(tx *bolt.Tx, projection, key string, target any) (bool, error) {
	records := tx.Bucket(bucketProjections).Bucket([]byte(projection))
	if records == nil {
		return false, nil
	}
	value := records.Get([]byte(key))
	if value == nil {
		return false, nil
	}
	if err := json.Unmarshal(value, target); err != nil {
		return false, fmt.Errorf("decode %s: %w", projection, err)
	}
	return true, nil
}

// recordUsageSpanTx remembers the setup of a runtime that starts.
func recordUsageSpanTx(tx *bolt.Tx, runtime model.AgentRuntime) error {
	if runtime.Profile == "" {
		return nil
	}
	var spans []usageSpan
	if _, err := readProjectionTx(tx, UsageRuntimesProjection, runtime.WorkItemID, &spans); err != nil {
		return err
	}
	spans = append(spans, usageSpan{RuntimeID: runtime.ID, Start: runtime.StartedAt.UTC(), Profile: runtime.Profile, Account: runtime.Account, Placement: runtime.Placement})
	if extra := len(spans) - usageSpans; extra > 0 {
		spans = slices.Delete(spans, 0, extra)
	}
	return putProjectionValue(tx, UsageRuntimesProjection, runtime.WorkItemID, spans)
}

// deleteItemUsageTx removes a deleted item's records. The series keeps its
// usage.
func deleteItemUsageTx(tx *bolt.Tx, itemID string) error {
	prefix := []byte(itemSourcePrefix(itemID))
	for _, name := range []string{UsageSourcesProjection, UsageBucketsProjection} {
		records := tx.Bucket(bucketProjections).Bucket([]byte(name))
		if records == nil {
			continue
		}
		var keys [][]byte
		cursor := records.Cursor()
		for key, _ := cursor.Seek(prefix); key != nil && bytes.HasPrefix(key, prefix); key, _ = cursor.Next() {
			keys = append(keys, bytes.Clone(key))
		}
		for _, key := range keys {
			if err := records.Delete(key); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{UsageItemsProjection, UsageRuntimesProjection} {
		if records := tx.Bucket(bucketProjections).Bucket([]byte(name)); records != nil {
			if err := records.Delete([]byte(itemID)); err != nil {
				return err
			}
		}
	}
	return nil
}

// itemSourcePrefix begins the name of each source of an item.
func itemSourcePrefix(itemID string) string { return "items/" + itemID + "/" }

// invocationSource names the calls made for an item outside any
// conversation, or for none.
func invocationSource(itemID string) string {
	if itemID == "" {
		return "invocations"
	}
	return itemSourcePrefix(itemID) + "invocations"
}

// RecordModelUsage counts model calls made outside any conversation, for an
// item or, without one, for the installation. provider bills for the
// harness's own login, which such calls use.
func (s *Server) RecordModelUsage(itemID, harness, provider string, records []driverprotocol.UsageRecord) error {
	if len(records) == 0 {
		return nil
	}
	batch := usageBatch{Source: invocationSource(itemID), ItemID: itemID, Harness: harness, Provider: provider, Own: true}
	for _, record := range records {
		record.Kind, record.Key = driverprotocol.UsageInvocation, ""
		batch.Entries = append(batch.Entries, usageEntry{UsageRecord: record, End: math.MaxInt64})
	}
	s.domainMu.LockFor("token usage")
	defer s.domainMu.Unlock()
	return s.database.db.Update(func(tx *bolt.Tx) error {
		if itemID != "" {
			if found, err := readProjectionTx(tx, ManifestProjection, itemID, &struct{}{}); err != nil {
				return err
			} else if !found {
				return apperr.NotFoundf("no item %s to count usage for", itemID)
			}
		}
		// Harnesses of one item share its source of calls.
		var source usageSource
		if found, err := readProjectionTx(tx, UsageSourcesProjection, batch.Source, &source); err != nil {
			return err
		} else if found && source.Harness != harness {
			source.Harness, source.Provider, source.Model = harness, "", ""
			if err := putProjectionValue(tx, UsageSourcesProjection, batch.Source, source); err != nil {
				return err
			}
		}
		return foldUsageTx(tx, batch, s.database.prices(), time.Now(), time.Local)
	})
}

// MaintainTokenUsage collapses old usage, at most once a day: hours to days,
// and the usage of items closed long ago to totals.
func (d *Database) MaintainTokenUsage(now time.Time, loc *time.Location) error {
	today := now.In(loc).Format(time.DateOnly)
	due := false
	if err := d.db.View(func(tx *bolt.Tx) error {
		var ledger usageLedger
		_, err := readProjectionTx(tx, UsageMetaProjection, usageLedgerKey, &ledger)
		due = ledger.Maintained != today
		return err
	}); err != nil || !due {
		return err
	}
	return d.db.Update(func(tx *bolt.Tx) error {
		var ledger usageLedger
		if _, err := readProjectionTx(tx, UsageMetaProjection, usageLedgerKey, &ledger); err != nil {
			return err
		}
		ledger.Maintained = today
		ledger.DaysBefore = max(ledger.DaysBefore, dayStart(now.Add(-usageHours), loc).Unix())
		for _, projection := range []string{UsageSeriesProjection, UsageBucketsProjection} {
			if err := collapseHoursTx(tx, projection, ledger.DaysBefore, loc); err != nil {
				return err
			}
		}
		if err := collapseClosedTx(tx, now.Add(-usageClosed)); err != nil {
			return err
		}
		return putProjectionValue(tx, UsageMetaProjection, usageLedgerKey, ledger)
	})
}

// collapseHoursTx merges the hours before a time into days.
func collapseHoursTx(tx *bolt.Tx, projection string, before int64, loc *time.Location) error {
	records := tx.Bucket(bucketProjections).Bucket([]byte(projection))
	if records == nil {
		return nil
	}
	merged := map[string]usageBucket{}
	var gone [][]byte
	if err := records.ForEach(func(key, value []byte) error {
		var bucket usageBucket
		if err := json.Unmarshal(value, &bucket); err != nil {
			return fmt.Errorf("decode usage bucket: %w", err)
		}
		if bucket.Grain != usageHour || bucket.Start >= before {
			return nil
		}
		gone = append(gone, bytes.Clone(key))
		source, _, sourced := strings.Cut(string(key), "\x00")
		bucket.Start, bucket.Grain = dayStart(time.Unix(bucket.Start, 0), loc).Unix(), usageDay
		name := usageBucketKey(bucket.Start, bucket.Grain, bucket.UsageDimensions)
		if sourced {
			name = source + "\x00" + name
		}
		total, ok := merged[name]
		if !ok {
			total = bucket
			total.Counters = model.TokenCounters{}
		}
		total.Counters.Add(bucket.Counters)
		merged[name] = total
		return nil
	}); err != nil {
		return err
	}
	return replaceBucketsTx(tx, projection, gone, merged)
}

// replaceBucketsTx deletes buckets and adds others to the ones there.
func replaceBucketsTx(tx *bolt.Tx, projection string, gone [][]byte, merged map[string]usageBucket) error {
	records := tx.Bucket(bucketProjections).Bucket([]byte(projection))
	for _, key := range gone {
		if err := records.Delete(key); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		bucket := merged[name]
		more := bucket.Counters
		bucket.Counters = model.TokenCounters{}
		if _, err := readProjectionTx(tx, projection, name, &bucket); err != nil {
			return err
		}
		if err := putUsageBucketTx(tx, projection, name, bucket, more, model.TokenCounters{}); err != nil {
			return err
		}
	}
	return nil
}

// collapseClosedTx merges each source of the items closed before a time into
// one bucket per set of dimensions.
func collapseClosedTx(tx *bolt.Tx, before time.Time) error {
	sources := tx.Bucket(bucketProjections).Bucket([]byte(UsageSourcesProjection))
	if sources == nil {
		return nil
	}
	old := map[string]usageSource{}
	closed := map[string]bool{}
	if err := sources.ForEach(func(key, value []byte) error {
		var source usageSource
		if err := json.Unmarshal(value, &source); err != nil {
			return fmt.Errorf("decode usage source: %w", err)
		}
		if source.ItemID == "" {
			return nil
		}
		done, known := closed[source.ItemID]
		if !known {
			var manifest struct {
				State     string    `json:"state"`
				ChangedAt time.Time `json:"state_changed_at"`
			}
			if _, err := readProjectionTx(tx, ManifestProjection, source.ItemID, &manifest); err != nil {
				return err
			}
			done = manifest.State == model.StateClosed && manifest.ChangedAt.Before(before)
			closed[source.ItemID] = done
		}
		// What a rebuild has yet to count is not collapsed before it.
		if done && source.Uncounted == 0 {
			old[string(key)] = source
		}
		return nil
	}); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		source := old[name]
		merged := map[string]usageBucket{}
		var gone [][]byte
		if err := eachUsageBucket(tx, name, func(key []byte, bucket usageBucket) error {
			if bucket.Grain == usageTotal {
				return nil
			}
			gone = append(gone, bytes.Clone(key))
			bucket.Start, bucket.Grain = source.Last.Unix(), usageTotal
			to := name + "\x00" + usageBucketKey(bucket.Start, bucket.Grain, bucket.UsageDimensions)
			total, ok := merged[to]
			if !ok {
				total = bucket
				total.Counters = model.TokenCounters{}
			}
			total.Counters.Add(bucket.Counters)
			merged[to] = total
			return nil
		}); err != nil {
			return err
		}
		if len(gone) > 0 {
			if err := replaceBucketsTx(tx, UsageBucketsProjection, gone, merged); err != nil {
				return err
			}
		}
		if len(gone) == 0 && source.Collapsed == source.Covered && len(source.Keys) == 0 {
			continue
		}
		source.Collapsed, source.Keys = source.Covered, nil
		if err := putProjectionValue(tx, UsageSourcesProjection, name, source); err != nil {
			return err
		}
	}
	return nil
}
