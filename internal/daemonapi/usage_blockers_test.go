package daemonapi_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/apiview"
	"github.com/regb/workitem/internal/daemonapi"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestUsageBlockerClearsAfterACheckPastItsReset(t *testing.T) {
	f := apitest.New(t)
	ctx := context.Background()
	repo := f.Repository(t, "test")
	created, err := f.Clients.Items.CreateItem(ctx, connect.NewRequest(&v1.CreateItemRequest{RepositoryId: repo, Title: "Limited"}))
	if err != nil {
		t.Fatal(err)
	}
	id := created.Msg.Item.Id
	reset := time.Now().Add(-time.Minute)
	added, err := f.Clients.Items.AddBlocker(ctx, connect.NewRequest(&v1.AddBlockerRequest{ItemId: id, Kind: v1.BlockerKind_BLOCKER_KIND_USAGE, Provider: "claude", Until: timestamppb.New(reset), FollowUp: "Continue where you left off."}))
	if err != nil {
		t.Fatal(err)
	}
	blocker := apiview.Blockers([]*v1.Blocker{added.Msg.Blocker})[0]
	var mu sync.Mutex
	remaining := 0.0
	checks := 0
	quota := func() *v1.GetUsageResponse {
		return &v1.GetUsageResponse{Enabled: true, Quotas: []*v1.UsageQuota{{Provider: "claude", Windows: []*v1.UsageWindow{{RemainingPercent: proto.Float64(remaining), ResetsAt: timestamppb.New(time.Now().Add(time.Hour))}}}}}
	}
	f.API().SetUsageCheck(func(context.Context, bool) (*v1.GetUsageResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		checks++
		return quota(), nil
	})
	// The last check predates the reset: the daemon checks again.
	f.API().SetUsageResult(quota(), reset.Add(-time.Minute))
	count := func() int { mu.Lock(); defer mu.Unlock(); return checks }
	clear := func() []*v1.Blocker {
		t.Helper()
		value, err := f.Clients.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: id}))
		if err != nil {
			t.Fatal(err)
		}
		m, err := f.App().Store.LoadManifest(value.Msg.Item.Id)
		if err != nil {
			t.Fatal(err)
		}
		f.API().ClearUsageBlocker(ctx, m, blocker, time.Now())
		for deadline := time.Now().Add(5 * time.Second); f.API().UsageSnapshot().Refreshing && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		value, err = f.Clients.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: id}))
		if err != nil {
			t.Fatal(err)
		}
		return value.Msg.Item.Blockers
	}
	if blockers := clear(); len(blockers) != 1 || count() != 1 {
		t.Fatalf("before a fresh check: %v, %d checks", blockers, count())
	}
	// A fresh check still shows the limit: the item keeps waiting.
	if blockers := clear(); len(blockers) != 1 || count() != 1 {
		t.Fatalf("still limited: %v, %d checks", blockers, count())
	}
	mu.Lock()
	remaining = 30
	mu.Unlock()
	f.API().SetUsageResult(quota(), time.Now())
	if blockers := clear(); len(blockers) != 0 {
		t.Fatalf("quota is back: %v", blockers)
	}
	value, err := f.Clients.Items.GetItem(ctx, connect.NewRequest(&v1.GetItemRequest{ItemId: id}))
	if err != nil {
		t.Fatal(err)
	}
	if followUps := value.Msg.Item.FollowUps; len(followUps) != 1 || followUps[0].Message != "Continue where you left off." {
		t.Fatalf("follow-ups: %v", followUps)
	}
}

// The reset a usage limit notice names holds the blocker even when the
// provider's usage shows no exhausted window, or no usage at all: an item
// stopped at 23:28 Zurich time on a limit that resets at 00:40 is not
// retried at 23:43.
func TestUsageBlockerWaitsForTheNoticeReset(t *testing.T) {
	now := time.Date(2026, 12, 10, 22, 28, 0, 0, time.UTC)
	notice := time.Date(2026, 12, 10, 23, 40, 0, 0, time.UTC)
	margin := 2 * time.Minute
	open := &v1.UsageQuota{Provider: "claude", Windows: []*v1.UsageWindow{{RemainingPercent: proto.Float64(3)}}}
	exhausted := func(reset time.Time) *v1.UsageQuota {
		return &v1.UsageQuota{Provider: "claude", Windows: []*v1.UsageWindow{{RemainingPercent: proto.Float64(0), ResetsAt: timestamppb.New(reset)}}}
	}
	past := now.Add(-time.Minute)
	for _, c := range []struct {
		name   string
		quota  *v1.UsageQuota
		notice *time.Time
		want   time.Time
	}{
		{"no usage", nil, &notice, notice.Add(margin)},
		{"usage shows quota left", open, &notice, notice.Add(margin)},
		{"usage resets earlier", exhausted(notice.Add(-time.Hour)), &notice, notice.Add(margin)},
		{"usage resets later", exhausted(notice.Add(48 * time.Hour)), &notice, notice.Add(48*time.Hour + margin)},
		{"no notice, usage reset", exhausted(notice), nil, notice.Add(margin)},
		{"no notice, quota left", open, nil, now.Add(15 * time.Minute)},
		{"no notice, no usage", nil, nil, now.Add(time.Hour)},
		{"notice already past", open, &past, now.Add(15 * time.Minute)},
	} {
		if got := daemonapi.UsageRetryAt(now, c.quota, c.notice); !got.Equal(c.want) {
			t.Errorf("%s: retry at %v, want %v", c.name, got, c.want)
		}
	}
}
