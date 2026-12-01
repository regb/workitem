package daemonapi_test

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
)

var listCLILoad = flag.Bool("list-cli-load", false, "sample real CLI and socket API alongside background refresh")
var listPressure = flag.Bool("list-pressure", false, "saturate four Go scheduler CPUs during list sampling")

func TestListCLIUnderLoad(t *testing.T) {
	if !*listCLILoad {
		t.Skip("pass -args -list-cli-load [-list-pressure]")
	}
	f := apitest.New(t)
	repos := make([]string, 17)
	for i := range repos {
		repos[i] = f.Repository(t, fmt.Sprintf("repo-%d", i))
	}
	ids := make([]string, 780)
	manifests := map[string]coordinator.ImportedManifest{}
	updates := []coordinator.ProjectionUpdate{}
	for i := range ids {
		id, _ := model.NewID()
		ids[i] = id
		m := model.NewManifest(id, fmt.Sprintf("load-%d", i), "load", nil, false, time.Now().UTC(), model.Repository{ID: repos[i%17]}, model.Checkout{})
		if i < 160 {
			m.State = model.StateActive
		} else {
			m.State = model.StateClosed
		}
		manifests[id] = coordinator.ImportedManifest{Manifest: m, Digest: id}
		raw, _ := json.Marshal(coordinator.AgentObservation{WorkItemID: id, Status: "busy", ProcessOnline: true, ObservedAt: time.Now().UTC()})
		updates = append(updates, coordinator.ProjectionUpdate{Projection: coordinator.AgentObservationProjection, Key: id, Value: raw})
	}
	if _, err := f.Core().Database().SyncImportedManifests(manifests, true); err != nil {
		t.Fatal(err)
	}
	if err := f.Core().Database().UpdateProjections(updates); err != nil {
		t.Fatal(err)
	}
	clients, owner := f.AgentClients(t, ids[0])
	token, err := credential.New(credential.Item, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Core().Database().SaveItemCredential(ids[0], owner.ID, token.Hash()); err != nil {
		t.Fatal(err)
	}
	clients = f.ClientsWith(t, func() (string, error) { return token.Token(), nil })
	tokenPath := filepath.Join(f.Root, "list-credential")
	if err := credential.Write(tokenPath, token); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var writes atomic.Int64
	var wg sync.WaitGroup
	if *listPressure {
		previous := runtime.GOMAXPROCS(4)
		defer runtime.GOMAXPROCS(previous)
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-ctx.Done():
						return
					default:
					}
					for range 100000 {
					}
				}
			}()
		}
	}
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
				_, err := f.Core().Database().Commit(coordinator.Command{ID: fmt.Sprintf("load-%d", n), Type: "load"}, []coordinator.PendingEvent{{ID: fmt.Sprintf("event-%d", n), ItemID: ids[n%70], Type: "load", Timestamp: time.Now().UTC()}}, nil)
				if err != nil {
					t.Errorf("load writer: %v", err)
					return
				}
				writes.Add(1)
				if n%7 == 0 {
					if err := f.Core().Database().UpdateProjections(updates[:70]); err != nil {
						t.Errorf("observation batch: %v", err)
						return
					}
				}
			}
		}
	}()
	defer func() { cancel(); wg.Wait() }()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append(append([]string{}, f.Env...), apitest.RunAsWi+"=1", "WI_ID="+ids[0], "WI_ITEM_CREDENTIAL_FILE="+tokenPath)
	samples := map[string][]time.Duration{}
	for range 100 {
		for _, kind := range []string{"socket-attention", "cli"} {
			start := time.Now()
			if kind == "cli" {
				cmd := exec.CommandContext(ctx, self, "list")
				cmd.Dir = f.Root
				cmd.Env = env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("list: %v %s", err, out)
				}
			} else {
				result, err := clients.Items.ListItems(ctx, connect.NewRequest(&v1.ListItemsRequest{Order: v1.ListOrder_LIST_ORDER_ATTENTION}))
				if err != nil {
					t.Fatal(err)
				}
				if len(result.Msg.Items) != 1 {
					t.Fatalf("visible rows: %d", len(result.Msg.Items))
				}
			}
			samples[kind] = append(samples[kind], time.Since(start))
		}
	}
	cancel()
	wg.Wait()
	t.Logf("durable writes=%d", writes.Load())
	if writes.Load() < 14 {
		t.Fatal("load writer did not sustain writes")
	}
	for kind, values := range samples {
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		t.Logf("%s pressure=%v n=%d p50=%s p95=%s p99=%s max=%s", kind, *listPressure, len(values), values[49], values[94], values[98], values[99])
		if values[99] > time.Second {
			t.Errorf("%s exceeded the one-second load-test budget: %s", kind, values[99])
		}
	}
}
