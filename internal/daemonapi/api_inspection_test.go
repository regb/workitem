package daemonapi_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// inspections records when each item's checkout was inspected: one Snapshot
// is one git status.
type inspections struct {
	mu sync.Mutex
	at map[string][]time.Time
}

func (i *inspections) of(item string) []time.Time {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]time.Time(nil), i.at[item]...)
}

type inspectedSlot struct {
	item string
	seen *inspections
}

func (s inspectedSlot) Path() string                         { return "/checkout/" + s.item }
func (s inspectedSlot) HostPath() string                     { return s.Path() }
func (s inspectedSlot) Ensure(context.Context) error         { return nil }
func (s inspectedSlot) Head(context.Context) (string, error) { return "head", nil }
func (s inspectedSlot) Snapshot(context.Context) (head, branch, status string, err error) {
	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	s.seen.at[s.item] = append(s.seen.at[s.item], time.Now())
	return "head", "branch", "", nil
}

// Each active checkout is inspected once per ten seconds, however many
// clients watch: a second periodic inspection doubled what an idle daemon
// costs. A refresh someone asks for still looks at once.
func TestWatchingAddsNoInspections(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	var items []string
	for _, slug := range []string{"one", "two"} {
		item, _ := activeItem(t, f, repo, slug)
		items = append(items, item.Id)
	}
	seen := &inspections{at: map[string][]time.Time{}}
	if err := f.Core().SetObservationSlots(t.Context(), func(_ context.Context, m model.Manifest) (coordinator.ObservationSlot, error) {
		return inspectedSlot{item: m.ID, seen: seen}, nil
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		stream, err := f.Clients.Events.Watch(t.Context(), connect.NewRequest(&v1.WatchRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		go func() {
			for stream.Receive() {
			}
		}()
	}

	refreshed := time.Now()
	call(t, f.Clients.Items.ListItems, &v1.ListItemsRequest{Inspect: true})
	for _, item := range items {
		if at := seen.of(item); at[len(at)-1].Before(refreshed) {
			t.Fatalf("an explicit refresh showed an inspection from before it: %v", at)
		}
	}

	watched := time.Now()
	time.Sleep(21 * time.Second)
	for _, item := range items {
		var periodic []time.Time
		for _, at := range seen.of(item) {
			if at.After(watched) {
				periodic = append(periodic, at)
			}
		}
		if len(periodic) < 2 || len(periodic) > 3 {
			t.Fatalf("%d inspections in 21 seconds, want one per 10: %v", len(periodic), periodic)
		}
		for i := 1; i < len(periodic); i++ {
			if gap := periodic[i].Sub(periodic[i-1]); gap < 8*time.Second {
				t.Fatalf("inspected again after %s", gap)
			}
		}
	}
}
