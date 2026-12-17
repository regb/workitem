package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

// usageAt is the time of the fixtures' usage: recent, so that it is kept by
// the hour, and away from an hour's and a day's end.
var usageAt = dayStart(time.Now().Add(-48*time.Hour), time.Local).Add(12*time.Hour + 5*time.Minute).UTC()

// usageLine is a native line of the test driver: a usage record.
func usageLine(key, name string, at time.Time, input, output int64) string {
	encoded, _ := json.Marshal(driverprotocol.UsageRecord{Key: key, Kind: driverprotocol.UsageRequest, Model: name, Timestamp: at, Input: input, Output: output})
	return string(encoded) + "\n"
}

func usageDecoder(_ context.Context, _ model.Conversation, records []ConversationRecord) (DecodedConversation, error) {
	out := DecodedConversation{Decoded: make([]bool, len(records))}
	for i, record := range records {
		var usage driverprotocol.UsageRecord
		if json.Unmarshal(record.Raw, &usage) != nil {
			continue
		}
		out.Decoded[i] = true
		if usage.Kind != "" {
			usage.Line = record.Line
			out.Usage = append(out.Usage, usage)
		}
	}
	return out, nil
}

func usageDrivers(decode ConversationDecoder) ConversationDecoders {
	return ConversationDecoders{"claude": {Decode: decode, UsageProvider: "claude", Usage: func(context.Context) (driverprotocol.UsageSupport, error) {
		return driverprotocol.UsageSupport{Coverage: driverprotocol.UsageCoverageComplete, Files: "{name}/subagents/agent-*.jsonl", Conversations: "sessions/claude/*.jsonl"}, nil
	}}}
}

// usageFixture is a server over an item with a conversation.
type usageFixture struct {
	*Server
	t      *testing.T
	path   string
	source string
}

func newUsageFixture(t *testing.T, contents string) usageFixture {
	t.Helper()
	db, root, path, source := conversationFixture(t, "claude", []byte(contents))
	return usageFixture{Server: &Server{database: db, dataRoot: root, conversationDecoders: usageDrivers(usageDecoder)}, t: t, path: path, source: source}
}

func (f usageFixture) imports() ConversationImportReport {
	f.t.Helper()
	report, err := importConversations(context.Background(), f.database, f.dataRoot, importOptions{usageFiles: true}, f.conversationDecoders, noLock{})
	if err != nil {
		f.t.Fatal(err)
	}
	return report
}

func (f usageFixture) append(path, data string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		f.t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(data); err != nil {
		f.t.Fatal(err)
	}
}

func (f usageFixture) rebuild() TokenUsageRebuild {
	f.t.Helper()
	report, err := f.RebuildTokenUsage(context.Background(), nil, nil)
	if err != nil || len(report.Warnings) > 0 {
		f.t.Fatalf("%+v %v", report, err)
	}
	return report
}

// totals checks that the item's totals, its buckets and the series agree,
// and returns them.
func (f usageFixture) totals() model.TokenCounters {
	f.t.Helper()
	usage, err := f.database.ItemTokenUsage([]string{importTestID})
	if err != nil {
		f.t.Fatal(err)
	}
	var total model.TokenCounters
	for _, row := range usage[importTestID].Rows {
		total.Add(row.Counters)
	}
	sum := func(q TokenUsageQuery) (out model.TokenCounters) {
		rows, err := f.database.QueryTokenUsage(q)
		if err != nil {
			f.t.Fatal(err)
		}
		for _, row := range rows {
			out.Add(row.Counters)
		}
		return out
	}
	if buckets := sum(TokenUsageQuery{ByItems: true, Items: []string{importTestID}}); buckets != total {
		f.t.Fatalf("buckets %+v, item %+v", buckets, total)
	}
	if series := sum(TokenUsageQuery{}); series != total {
		f.t.Fatalf("series %+v, item %+v", series, total)
	}
	return total
}

func (f usageFixture) want(input, output, requests int64) {
	f.t.Helper()
	if got := f.totals(); got.Input != input || got.Output != output || got.Requests != requests {
		f.t.Fatalf("got %d in, %d out, %d requests; want %d, %d, %d", got.Input, got.Output, got.Requests, input, output, requests)
	}
}

// A request repeated over several lines counts once, with its largest
// values, also when an import comes between them.
func TestUsageCountsARepeatedRequestOnce(t *testing.T) {
	f := newUsageFixture(t, usageLine("a", "claude-opus-5-5", usageAt, 10, 1)+usageLine("a", "claude-opus-5-5", usageAt, 10, 5))
	f.imports()
	f.want(10, 5, 1)
	f.append(f.path, usageLine("a", "claude-opus-5-5", usageAt.Add(time.Hour), 10, 50)+usageLine("a", "claude-opus-5-5", usageAt, 10, 3)+usageLine("b", "claude-opus-5-5", usageAt, 1, 1))
	f.imports()
	f.want(11, 51, 2)
	f.imports()
	f.want(11, 51, 2)
	// $4 and $20 per million tokens.
	if got := f.totals(); got.CostNanoUSD != 11*4000+51*20000 || got.UnpricedTokens != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestUsageSurvivesADaemonRestart(t *testing.T) {
	f := newUsageFixture(t, usageLine("a", "m", usageAt, 10, 1))
	f.imports()
	if err := f.database.Close(); err != nil {
		t.Fatal(err)
	}
	f.append(f.path, usageLine("a", "m", usageAt, 10, 4)+usageLine("b", "m", usageAt, 1, 1))
	db, err := OpenDatabase(f.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f.database = db
	f.imports()
	f.want(11, 5, 2)
	if got := f.totals(); got.UnpricedTokens != 16 || got.CostNanoUSD != 0 {
		t.Fatalf("a model without a price: %+v", got)
	}
}

func TestUsageOfARewrittenFileReplacesItsContribution(t *testing.T) {
	f := newUsageFixture(t, usageLine("a", "m", usageAt, 10, 1)+usageLine("b", "m", usageAt, 20, 2))
	f.imports()
	if err := os.WriteFile(f.path, []byte(usageLine("c", "n", usageAt.Add(time.Hour), 5, 5)), 0o600); err != nil {
		t.Fatal(err)
	}
	f.imports()
	f.want(5, 5, 1)
	usage, _ := f.database.ItemTokenUsage([]string{importTestID})
	if rows := usage[importTestID].Rows; len(rows) != 1 || rows[0].Model != "n" {
		t.Fatalf("%+v", rows)
	}
}

// setConversation makes the item's conversation the one at a locator.
func (f usageFixture) setConversation(locator string) {
	f.t.Helper()
	err := f.database.db.Update(func(tx *bolt.Tx) error {
		var manifest model.Manifest
		if _, err := readProjectionTx(tx, ManifestProjection, importTestID, &manifest); err != nil {
			return err
		}
		manifest.PrimaryConversation.Locator = locator
		return putProjectionValue(tx, ManifestProjection, importTestID, manifest)
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestUsageOfAForkStartsAfterTheCopy(t *testing.T) {
	history := usageLine("a", "m", usageAt, 10, 1)
	f := newUsageFixture(t, history)
	f.imports()
	// Written since the last import, and copied too.
	late := usageLine("b", "m", usageAt, 20, 2)
	f.append(f.path, late)
	locator := filepath.Join("sessions", "claude", "fork.jsonl")
	fork := filepath.Join(filepath.Dir(f.path), "fork.jsonl")
	f.append(fork, history+late)
	if err := f.ForkTokenUsage(context.Background(), importTestID, locator); err != nil {
		t.Fatal(err)
	}
	f.setConversation(locator)
	f.append(fork, usageLine("c", "m", usageAt, 30, 3))
	f.imports()
	f.want(60, 6, 3)
	f.rebuild()
	f.want(60, 6, 3)
}

// A conversation forked before the ledger existed is recognized by the
// requests it shares with the one it was copied from.
func TestRebuildCountsWhatPredatesTheLedgerOnce(t *testing.T) {
	history := usageLine("a", "m", usageAt, 10, 1) + usageLine("a", "m", usageAt, 10, 2) + usageLine("b", "m", usageAt, 20, 2)
	f := newUsageFixture(t, history)
	f.setConversation(filepath.Join("sessions", "claude", "fork.jsonl"))
	fork := filepath.Join(filepath.Dir(f.path), "fork.jsonl")
	f.append(fork, history+usageLine("c", "m", usageAt, 30, 3))
	f.append(filepath.Join(filepath.Dir(f.path), "fork", "subagents", "agent-1.jsonl"), usageLine("s", "small", usageAt, 100, 10))
	// Imported by a version without the ledger.
	f.imports()
	if err := f.database.db.Update(func(tx *bolt.Tx) error {
		for _, name := range []string{UsageSourcesProjection, UsageBucketsProjection, UsageItemsProjection, UsageSeriesProjection} {
			if err := tx.Bucket(bucketProjections).DeleteBucket([]byte(name)); err != nil {
				return err
			}
		}
		return tx.Bucket(bucketSourceOffsets).Delete([]byte(filepath.Join("items", importTestID, "sessions", "claude", "fork", "subagents", "agent-1.jsonl")))
	}); err != nil {
		t.Fatal(err)
	}
	uncounted := func() bool {
		usage, err := f.database.ItemTokenUsage([]string{importTestID})
		if err != nil || len(usage[importTestID].Sources) != 1 {
			t.Fatalf("%+v %v", usage, err)
		}
		return usage[importTestID].Sources[0].Uncounted
	}
	if !uncounted() {
		t.Fatal("the conversation looks counted")
	}
	// New usage counts at once, its subagents' not before the rest.
	f.append(fork, usageLine("d", "m", usageAt, 40, 4))
	f.imports()
	f.want(40, 4, 1)
	if !uncounted() {
		t.Fatal("the older usage looks counted")
	}
	for range 2 {
		f.rebuild()
		f.want(200, 21, 5)
		if uncounted() {
			t.Fatal("the rebuild left usage uncounted")
		}
	}
	f.append(fork, usageLine("e", "m", usageAt, 1, 1))
	f.imports()
	f.want(201, 22, 6)
}

func TestSubagentFilesCountForTheItem(t *testing.T) {
	f := newUsageFixture(t, usageLine("a", "claude-opus-5-5", usageAt, 10, 1))
	agent := filepath.Join(strings.TrimSuffix(f.path, ".jsonl"), "subagents", "agent-1.jsonl")
	f.append(agent, usageLine("s", "claude-haiku-5-5", usageAt, 100, 10)+usageLine("s", "claude-haiku-5-5", usageAt, 100, 20))
	// A link out of the conversation directory is not followed.
	secret := filepath.Join(t.TempDir(), "secret.jsonl")
	f.append(secret, usageLine("x", "secret", usageAt, 1000, 1000))
	if err := os.Symlink(secret, filepath.Join(filepath.Dir(agent), "agent-2.jsonl")); err != nil {
		t.Fatal(err)
	}
	f.imports()
	f.want(110, 21, 2)
	f.append(agent, usageLine("t", "claude-haiku-5-5", usageAt, 1, 1))
	f.imports()
	f.want(111, 22, 3)
	rows, err := f.database.QueryTokenUsage(TokenUsageQuery{GroupBy: []string{UsageByKind, UsageByModel}})
	if err != nil || len(rows) != 2 || !reflect.DeepEqual(rows[1].Keys, []string{driverprotocol.UsageSubagent, "claude-haiku-5-5"}) {
		t.Fatalf("%+v %v", rows, err)
	}
	// The subagent's file is no conversation of the item.
	var index ConversationIndex
	if _, err := f.database.ReadProjection(ConversationProjection, importTestID, &index); err != nil || index.Source != f.source {
		t.Fatalf("%+v %v", index, err)
	}
}

func TestUsageBoundsWhatDriversReport(t *testing.T) {
	encode := func(r driverprotocol.UsageRecord) string {
		data, _ := json.Marshal(r)
		return string(data) + "\n"
	}
	f := newUsageFixture(t, "{broken\n"+encode(driverprotocol.UsageRecord{Key: "a", Kind: "request", Model: "m\n" + strings.Repeat("x", 500), Timestamp: time.Unix(0, 0), Input: -5, Output: 3, Reasoning: 99, CacheWrite: 2, CacheWriteLong: 7})+
		encode(driverprotocol.UsageRecord{Key: strings.Repeat("k", 1000), Kind: "request", Timestamp: usageAt.AddDate(50, 0, 0), Input: math.MaxInt64}))
	if report := f.imports(); report.MalformedLines != 1 {
		t.Fatalf("%+v", report)
	}
	got := f.totals()
	if want := (model.TokenCounters{Input: maxRequestTokens, Output: 3, Reasoning: 3, CacheWrite: 2, CacheWriteLong: 2, Requests: 2, UnpricedTokens: maxRequestTokens + 5}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	usage, _ := f.database.ItemTokenUsage([]string{importTestID})
	for _, row := range usage[importTestID].Rows {
		if len(row.Model) > 128 || strings.Contains(row.Model, "\n") {
			t.Fatalf("model %q", row.Model)
		}
	}
	if usage[importTestID].First.Year() < 2020 || usage[importTestID].Last.After(time.Now().Add(time.Hour)) {
		t.Fatalf("times: %+v", usage[importTestID])
	}

	var full model.TokenCounters
	full.Add(model.TokenCounters{Input: math.MaxInt64 - 1})
	full.Add(model.TokenCounters{Input: 5, Output: math.MaxInt64})
	if full.Input != math.MaxInt64 || full.Tokens() != math.MaxInt64 {
		t.Fatalf("overflow: %+v", full)
	}
}

// Usage for a line the driver was not given commits nothing: the import
// tries the lines again.
func TestUsageOfAnUnknownLineFailsTheImport(t *testing.T) {
	f := newUsageFixture(t, usageLine("a", "m", usageAt, 10, 1))
	f.conversationDecoders = usageDrivers(func(ctx context.Context, c model.Conversation, records []ConversationRecord) (DecodedConversation, error) {
		out, err := usageDecoder(ctx, c, records)
		out.Usage[0].Line = 7
		return out, err
	})
	if report := f.imports(); len(report.Warnings) != 1 {
		t.Fatalf("%+v", report)
	}
	f.want(0, 0, 0)
	f.conversationDecoders = usageDrivers(usageDecoder)
	f.imports()
	f.want(10, 1, 1)
}

func TestInterruptedImportCountsEachLineOnce(t *testing.T) {
	var contents strings.Builder
	const requests = runtimeBatchRecords + runtimeBatchRecords/2
	for i := range requests {
		contents.WriteString(usageLine(fmt.Sprint(i), "m", usageAt, 2, 1))
	}
	f := newUsageFixture(t, contents.String())
	calls := 0
	f.conversationDecoders = usageDrivers(func(ctx context.Context, c model.Conversation, records []ConversationRecord) (DecodedConversation, error) {
		if calls++; calls == 2 {
			return DecodedConversation{}, errors.New("interrupted")
		}
		return usageDecoder(ctx, c, records)
	})
	f.imports()
	f.want(2*runtimeBatchRecords, runtimeBatchRecords, runtimeBatchRecords)
	f.imports()
	f.want(2*requests, requests, requests)
	f.rebuild()
	f.want(2*requests, requests, requests)
}

// A source whose usage events are only a fallback counts them until it
// shows a precise record.
func TestFallbackUsageStopsAtAPreciseRecord(t *testing.T) {
	line := func(r driverprotocol.UsageRecord) string {
		r.Timestamp = usageAt
		data, _ := json.Marshal(r)
		return string(data) + "\n"
	}
	f := newUsageFixture(t, line(driverprotocol.UsageRecord{Kind: driverprotocol.UsageModel, Model: "gpt"})+
		line(driverprotocol.UsageRecord{Kind: "request", Key: "total:1", Input: 1, Fallback: true})+
		line(driverprotocol.UsageRecord{Kind: "request", Key: "total:1", Input: 1, Fallback: true})+
		line(driverprotocol.UsageRecord{Kind: "request", Key: "r2", Model: "gpt", Input: 10})+
		line(driverprotocol.UsageRecord{Kind: "request", Key: "total:11", Input: 10, Fallback: true})+
		line(driverprotocol.UsageRecord{Kind: "compaction", Key: "c", Missing: true})+
		line(driverprotocol.UsageRecord{Kind: "compaction", Key: "c", Missing: true}))
	f.imports()
	f.want(11, 0, 2)
	usage, _ := f.database.ItemTokenUsage([]string{importTestID})
	if u := usage[importTestID]; len(u.Rows) != 1 || u.Rows[0].Model != "gpt" || u.Sources[0].Missing != 1 {
		t.Fatalf("%+v", u)
	}
}

func TestUsageIsAttributedToTheRuntimeOfItsTime(t *testing.T) {
	line := func(key string, at time.Time, provider string) string {
		data, _ := json.Marshal(driverprotocol.UsageRecord{Key: key, Kind: "request", Model: "m", Provider: provider, Timestamp: at, Input: 1})
		return string(data) + "\n"
	}
	f := newUsageFixture(t, line("before", usageAt.Add(-time.Hour), "")+line("first", usageAt, "")+line("second", usageAt.Add(2*time.Hour), "")+line("other", usageAt.Add(2*time.Hour), "kimi"))
	if err := f.database.db.Update(func(tx *bolt.Tx) error {
		for i, account := range []string{"claude/first", "anthropic-api/second"} {
			runtime := model.AgentRuntime{ID: account, WorkItemID: importTestID, StartedAt: usageAt.Add(time.Duration(i)*time.Hour - time.Minute), Profile: fmt.Sprint("p", i), Account: account, Placement: "local"}
			if err := recordUsageSpanTx(tx, runtime); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.imports()
	rows, err := f.database.QueryTokenUsage(TokenUsageQuery{GroupBy: []string{UsageByProfile, UsageByProvider, UsageByAccount}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, row := range rows {
		got[strings.Join(row.Keys, "|")] = row.Counters.Input
	}
	for _, key := range []string{"|claude|", "p0|claude|claude/first", "p1|anthropic-api|anthropic-api/second", "p1|kimi|"} {
		if key == "|claude|" {
			// The default profile's name, whatever it is.
			for name := range maps.Keys(got) {
				if strings.HasSuffix(name, "|claude|") {
					key = name
				}
			}
		}
		if got[key] != 1 {
			t.Errorf("no usage of %s in %v", key, got)
		}
	}
	for i := range usageSpans + 5 {
		if err := f.database.db.Update(func(tx *bolt.Tx) error {
			return recordUsageSpanTx(tx, model.AgentRuntime{ID: fmt.Sprint(i), WorkItemID: importTestID, Profile: "p", StartedAt: usageAt})
		}); err != nil {
			t.Fatal(err)
		}
	}
	var spans []usageSpan
	if _, err := f.database.ReadProjection(UsageRuntimesProjection, importTestID, &spans); err != nil || len(spans) != usageSpans {
		t.Fatalf("%d spans, %v", len(spans), err)
	}
}

func TestOldUsageCollapsesWithoutChangingTotals(t *testing.T) {
	old := dayStart(usageAt.Add(-60*24*time.Hour), time.Local).Add(9 * time.Hour).UTC()
	f := newUsageFixture(t, usageLine("a", "m", old, 10, 1)+usageLine("b", "m", old.Add(3*time.Hour), 20, 2)+usageLine("c", "m", usageAt, 5, 5))
	f.imports()
	count := func(projection string) int {
		records, err := f.database.ListProjection(projection)
		if err != nil {
			t.Fatal(err)
		}
		return len(records)
	}
	if count(UsageBucketsProjection) != 3 || count(UsageSeriesProjection) != 3 {
		t.Fatal("usage is not kept by the hour")
	}
	days := func() string {
		rows, err := f.database.QueryTokenUsage(TokenUsageQuery{GroupBy: []string{UsageByDay}})
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(rows)
	}
	before := days()
	now := time.Now()
	if err := f.database.MaintainTokenUsage(now, time.Local); err != nil {
		t.Fatal(err)
	}
	if count(UsageBucketsProjection) != 2 || count(UsageSeriesProjection) != 2 || days() != before {
		t.Fatalf("%d buckets, %d in the series\n%s\n%s", count(UsageBucketsProjection), count(UsageSeriesProjection), before, days())
	}
	f.want(35, 8, 3)
	// A late repeat of a request whose hour is gone, and older usage.
	f.append(f.path, usageLine("b", "m", old.Add(3*time.Hour), 20, 7)+usageLine("d", "m", old, 1, 1))
	f.imports()
	f.want(36, 14, 4)
	f.rebuild()
	f.want(36, 14, 4)
	if count(UsageBucketsProjection) != 2 || count(UsageSeriesProjection) != 2 {
		t.Fatal("old usage is kept by the hour again")
	}

	// Closed for long: one bucket per dimensions, which a rebuild leaves.
	if err := f.database.db.Update(func(tx *bolt.Tx) error {
		var manifest model.Manifest
		if _, err := readProjectionTx(tx, ManifestProjection, importTestID, &manifest); err != nil {
			return err
		}
		manifest.State, manifest.StateChangedAt = model.StateClosed, now
		return putProjectionValue(tx, ManifestProjection, importTestID, manifest)
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.database.MaintainTokenUsage(now.Add(usageClosed+48*time.Hour), time.Local); err != nil {
		t.Fatal(err)
	}
	if count(UsageBucketsProjection) != 1 || count(UsageSeriesProjection) != 2 {
		t.Fatalf("%d buckets, %d in the series", count(UsageBucketsProjection), count(UsageSeriesProjection))
	}
	f.want(36, 14, 4)
	f.rebuild()
	f.want(36, 14, 4)
	f.append(f.path, usageLine("e", "m", usageAt, 1, 1))
	f.imports()
	f.want(37, 15, 5)
	f.rebuild()
	f.want(37, 15, 5)
}

func TestDeletingAnItemKeepsTheSeries(t *testing.T) {
	f := newUsageFixture(t, usageLine("a", "m", usageAt, 10, 1))
	f.imports()
	if err := f.database.db.Update(func(tx *bolt.Tx) error { return deleteItemUsageTx(tx, importTestID) }); err != nil {
		t.Fatal(err)
	}
	for _, projection := range []string{UsageSourcesProjection, UsageBucketsProjection, UsageItemsProjection} {
		if records, err := f.database.ListProjection(projection); err != nil || len(records) != 0 {
			t.Errorf("%s: %v %v", projection, records, err)
		}
	}
	rows, err := f.database.QueryTokenUsage(TokenUsageQuery{})
	if err != nil || len(rows) != 1 || rows[0].Counters.Input != 10 {
		t.Fatalf("%+v %v", rows, err)
	}
}

func TestQueryGroupsInAZone(t *testing.T) {
	// 23:30 UTC on Sunday 2026-11-29 is Monday in Zurich, and December
	// begins there an hour before it does in UTC.
	sunday, month := time.Date(2026, 11, 29, 23, 30, 0, 0, time.UTC), time.Date(2026, 11, 30, 23, 30, 0, 0, time.UTC)
	f := newUsageFixture(t, usageLine("a", "m", sunday, 1, 0)+usageLine("b", "n", month, 2, 0))
	f.imports()
	zurich := time.FixedZone("CET", 3600)
	keys := func(q TokenUsageQuery) string {
		rows, err := f.database.QueryTokenUsage(q)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, row := range rows {
			out = append(out, fmt.Sprintf("%s=%d", strings.Join(row.Keys, ","), row.Counters.Input))
		}
		return strings.Join(out, " ")
	}
	for _, test := range []struct {
		q    TokenUsageQuery
		want string
	}{
		{TokenUsageQuery{GroupBy: []string{UsageByDay}, Zone: time.UTC}, "2026-11-29=1 2026-11-30=2"},
		{TokenUsageQuery{GroupBy: []string{UsageByDay}, Zone: zurich}, "2026-11-30=1 2026-12-01=2"},
		{TokenUsageQuery{GroupBy: []string{UsageByWeek}, Zone: time.UTC}, "2026-11-23=1 2026-11-30=2"},
		{TokenUsageQuery{GroupBy: []string{UsageByWeek}, Zone: zurich}, "2026-11-30=3"},
		{TokenUsageQuery{GroupBy: []string{UsageByMonth}, Zone: zurich}, "2026-11-01=1 2026-12-01=2"},
		{TokenUsageQuery{GroupBy: []string{UsageByModel}, Since: month.Add(-time.Hour)}, "n=2"},
		{TokenUsageQuery{GroupBy: []string{UsageByModel}, Until: month.Truncate(time.Hour)}, "m=1"},
		{TokenUsageQuery{GroupBy: []string{UsageByItem}, UsageDimensions: model.UsageDimensions{Model: "n"}}, importTestID + "=2"},
		{TokenUsageQuery{ByItems: true}, ""},
	} {
		if got := keys(test.q); got != test.want {
			t.Errorf("%+v: %s, want %s", test.q, got, test.want)
		}
	}
	if _, err := f.database.QueryTokenUsage(TokenUsageQuery{GroupBy: []string{"mood"}}); !errors.Is(err, apperr.Invalid) {
		t.Fatalf("unknown dimension: %v", err)
	}
}

func TestPricesAndInvocations(t *testing.T) {
	f := newUsageFixture(t, usageLine("a", "new-model", usageAt, 1000, 0))
	f.imports()
	if got := f.totals(); got.UnpricedTokens != 1000 {
		t.Fatalf("%+v", got)
	}
	// Called for the item, and for none.
	call := []driverprotocol.UsageRecord{{Model: "new-model", Timestamp: usageAt, Input: 500, Output: 1, NativeCostMicroUSD: 7}}
	if err := f.RecordModelUsage(importTestID, "claude", "claude", call); err != nil {
		t.Fatal(err)
	}
	if got := f.totals(); got.Input != 1500 || got.CostNanoUSD != 7000 || got.UnpricedTokens != 1000 || got.Requests != 2 {
		t.Fatalf("the harness's price: %+v", got)
	}
	if err := f.RecordModelUsage("01KZYHGDCECSFS4BJ2SNTQP49W", "claude", "claude", call); !errors.Is(err, apperr.NotFound) {
		t.Fatalf("an unknown item: %v", err)
	}
	// A model the catalog did not have before is priced for all time.
	f.syncPrices(time.Now(), model.ModelPrice{Provider: "claude", Model: "new-model", Rates: model.TokenRates{Input: 1}})
	f.rebuild()
	if got := f.totals(); got.Input != 1500 || got.CostNanoUSD != 1_500_000 || got.UnpricedTokens != 0 || got.Requests != 2 {
		t.Fatalf("after pricing again: %+v", got)
	}
	if err := f.RecordModelUsage("", "claude", "claude", call); err != nil {
		t.Fatal(err)
	}
	rows, err := f.database.QueryTokenUsage(TokenUsageQuery{})
	if err != nil || rows[0].Counters.Input != 2000 {
		t.Fatalf("%+v %v", rows, err)
	}
}

func (f usageFixture) syncPrices(at time.Time, prices ...model.ModelPrice) {
	f.t.Helper()
	if err := f.SyncModelPrices("https://prices.example/api.json", prices, at); err != nil {
		f.t.Fatal(err)
	}
}

func TestSyncedPricesApplyFromThenOn(t *testing.T) {
	price := func(input float64) model.ModelPrice {
		return model.ModelPrice{Provider: "claude", Model: "claude-opus-5-5", Rates: model.TokenRates{Input: input}}
	}
	f := newUsageFixture(t, usageLine("a", "claude-opus-5-5", usageAt, 1000, 0))
	f.imports()
	if before, err := f.database.ModelPrices(); err != nil || !before.SyncedAt.IsZero() || before.Source == "" || len(before.Prices) == 0 {
		t.Fatalf("before any sync: %+v %v", before, err)
	}
	// The build's $4 per million stay the price of what was used before.
	f.syncPrices(usageAt.Add(time.Hour), price(10))
	f.append(f.path, usageLine("b", "claude-opus-5-5", usageAt.Add(30*time.Minute), 1000, 0)+usageLine("c", "claude-opus-5-5", usageAt.Add(2*time.Hour), 1000, 0))
	f.imports()
	want := func(nanoUSD int64) {
		t.Helper()
		if got := f.totals().CostNanoUSD; got != nanoUSD {
			t.Fatalf("%d, want %d", got, nanoUSD)
		}
	}
	want(1000 * (4000 + 4000 + 10000))
	f.rebuild()
	want(1000 * (4000 + 4000 + 10000))

	// They survive a restart, with the models this catalog lacked.
	if err := f.database.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := OpenDatabase(f.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f.database = db
	f.rebuild()
	want(1000 * (4000 + 4000 + 10000))
	after, err := db.ModelPrices()
	if err != nil || after.Source != "https://prices.example/api.json" || !after.SyncedAt.Equal(usageAt.Add(time.Hour)) {
		t.Fatalf("%q %v %v", after.Source, after.SyncedAt, err)
	}
	if _, ok := db.prices().Find("claude", "claude-haiku-5-5", time.Now()); !ok {
		t.Fatal("a model the catalog dropped lost its price")
	}

	for name, bad := range map[string][]model.ModelPrice{"none": nil, "an invalid one": {{Provider: "claude"}}} {
		if err := f.SyncModelPrices("x", bad, time.Now()); !errors.Is(err, apperr.Invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if kept, _ := db.ModelPrices(); !reflect.DeepEqual(kept, after) {
		t.Fatal("a refused sync changed the prices")
	}
}

// Opening the database drops the prices operators set with earlier versions,
// and synced ones it cannot read.
func TestOpeningDropsFormerAndUnreadablePrices(t *testing.T) {
	root := t.TempDir()
	db, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.db.Update(func(tx *bolt.Tx) error {
		if err := putProjectionValue(tx, UsageMetaProjection, formerPricesKey, map[string]any{"revision": 1, "prices": []model.ModelPrice{{Provider: "claude", Model: "claude-*"}}}); err != nil {
			return err
		}
		return putProjectionValue(tx, UsageMetaProjection, usagePricesKey, "not prices")
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = OpenDatabase(root); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if price, ok := db.prices().Find("claude", "claude-opus-5-5", time.Now()); !ok || price.Rates.Input != 4 {
		t.Fatalf("%+v", price)
	}
	if err := db.db.View(func(tx *bolt.Tx) error {
		for _, key := range []string{formerPricesKey, usagePricesKey} {
			if found, err := readProjectionTx(tx, UsageMetaProjection, key, new(any)); found || err != nil {
				t.Errorf("%s: %v %v", key, found, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
