package daemonapi

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/config"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/store"
	"github.com/regb/workitem/internal/testutil"
)

var listLoad = flag.Bool("list-load", false, "sample ListItems with 780 records and sustained writes")

// TestListItemsLoad measures the whole handler, including visibility and row
// assembly, not just ranking. All storage is in the isolated test tree.
func TestListItemsLoad(t *testing.T) {
	if !*listLoad {
		t.Skip("pass -args -list-load for latency samples")
	}
	root := t.TempDir()
	core, err := coordinator.NewServer(root, filepath.Join(testutil.ShortTempDir(t), "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	repos := make([]string, 17)
	for i := range repos {
		id, _ := model.NewID()
		repos[i] = id
		now := time.Now().UTC()
		if _, err := core.Database().RegisterRepository(coordinator.RegisterRepositoryCommand{ID: id, ProtocolVersion: coordinator.ProtocolVersion, Repository: model.OwnedRepository{ID: id, Name: fmt.Sprintf("repo-%d", i), IntegrationBranch: "main", CreatedAt: now}, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	manifests := map[string]coordinator.ImportedManifest{}
	ids := make([]string, 780)
	updates := []coordinator.ProjectionUpdate{}
	for i := range ids {
		id, _ := model.NewID()
		ids[i] = id
		m := model.NewManifest(id, fmt.Sprintf("load-%d", i), "load", nil, false, time.Now().UTC(), model.Repository{ID: repos[i%17]}, model.Checkout{})
		if i < 70 {
			m.State = model.StateActive
		} else if i >= 160 {
			m.State = model.StateClosed
		}
		manifests[id] = coordinator.ImportedManifest{Manifest: m, Digest: id}
		raw, _ := json.Marshal(coordinator.AgentObservation{WorkItemID: id, Status: "busy", ProcessOnline: true, ObservedAt: time.Now().UTC()})
		updates = append(updates, coordinator.ProjectionUpdate{Projection: coordinator.AgentObservationProjection, Key: id, Value: raw})
	}
	if _, err := core.Database().SyncImportedManifests(manifests, true); err != nil {
		t.Fatal(err)
	}
	if err := core.Database().UpdateProjections(updates); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := app.New(store.New(root), nil)
	a.ReviewCaptures = app.NewReviewCaptureQueue(ctx, func(context.Context, string) {})
	defer a.ReviewCaptures.Close()
	s := &Server{Core: core, Local: core.LocalClient(), App: a, Config: config.Default(), jobs: newJobRegistry(ctx)}
	ctx = context.WithValue(ctx, identityKey{}, identity{principal: principal{kind: credential.Item, itemID: ids[0]}})
	var writes atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(time.Second / 14)
		defer ticker.Stop()
		n := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				n++
				_, err := core.Database().Commit(coordinator.Command{ID: fmt.Sprintf("load-%d", n), Type: "load"}, []coordinator.PendingEvent{{ID: fmt.Sprintf("event-%d", n), ItemID: ids[n%70], Type: "load", Timestamp: time.Now().UTC()}}, nil)
				if err != nil {
					t.Errorf("load writer: %v", err)
					return
				}
				writes.Add(1)
				if n%7 == 0 {
					if err := core.Database().UpdateProjections(updates[:70]); err != nil {
						t.Errorf("observation batch: %v", err)
						return
					}
				}
			}
		}
	}()
	defer func() { cancel(); wg.Wait() }()
	samples := map[string][]time.Duration{}
	for i := 0; i < 300; i++ {
		for _, kind := range []string{"updated", "attention"} {
			order := v1.ListOrder_LIST_ORDER_UPDATED
			if kind == "attention" {
				order = v1.ListOrder_LIST_ORDER_ATTENTION
			}
			start := time.Now()
			result, err := s.ListItems(ctx, connect.NewRequest(&v1.ListItemsRequest{Order: order}))
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Msg.Items) != 1 {
				t.Fatalf("visible rows: %d", len(result.Msg.Items))
			}
			samples[kind] = append(samples[kind], time.Since(start))
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	wg.Wait()
	t.Logf("durable writes=%d", writes.Load())
	if writes.Load() < 14 {
		t.Fatal("load writer did not sustain writes")
	}
	for kind, values := range samples {
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		t.Logf("%s n=%d p50=%s p95=%s p99=%s max=%s", kind, len(values), values[149], values[284], values[296], values[299])
	}
}
