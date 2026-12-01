package coordinator

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/testutil"
)

var listLoad = flag.Bool("list-load", false, "run projected list latency samples")

// TestListProjectionLoad is opt-in because its sample window takes a minute.
// Go's -cpuprofile, -mutexprofile and -blockprofile flags capture the same run.
func TestListProjectionLoad(t *testing.T) {
	if !*listLoad {
		t.Skip("pass -args -list-load for latency samples")
	}
	root := t.TempDir()
	db, err := OpenDatabase(root)
	if err != nil {
		t.Fatal(err)
	}
	repos := []string{}
	for i := 0; i < 17; i++ {
		id, _ := model.NewID()
		repos = append(repos, id)
		if _, err := db.RegisterRepository(repositoryTestCommand(id, fmt.Sprintf("repo-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	items := make([]model.Manifest, 780)
	now := time.Now().UTC()
	for i := range items {
		id, _ := model.NewID()
		m := testManifest(id, fmt.Sprintf("item-%d", i), "load", now)
		m.Repository.ID = repos[i%17]
		if i >= 160 {
			m.State = model.StateClosed
		}
		if i < 70 {
			m.PrimaryConversation = &model.Conversation{Driver: "pi", ID: id, Locator: "sessions/pi/" + id + ".jsonl"}
			path := filepath.Join(root, "items", id, "sessions", "pi", id+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(`{"type":"message","timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"fixture"}]}}`+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		items[i] = m
	}
	importItems(t, db, items...)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(root, filepath.Join(testutil.ShortTempDir(t), "daemon.sock"), testConversationDecoders)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Observation reconciliation contends with sustained durable event writes.
	type passStats struct {
		writes, reconciles     int
		maxWrite, maxReconcile time.Duration
	}
	stats := passStats{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second / 14)
		defer ticker.Stop()
		n := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				id := items[n%70].ID
				n++
				start := time.Now()
				_, err := server.database.Commit(Command{ID: fmt.Sprintf("load-%d", n), Type: "load"}, []PendingEvent{{ID: fmt.Sprintf("event-%d", n), ItemID: id, Type: "load", Timestamp: time.Now().UTC()}}, nil)
				if err != nil {
					t.Errorf("load writer: %v", err)
					return
				}
				stats.writes++
				stats.maxWrite = max(stats.maxWrite, time.Since(start))
				if n%7 == 0 {
					start = time.Now()
					server.domainMu.Lock()
					err := server.observer.ReconcileActionability(ctx)
					server.domainMu.Unlock()
					if err != nil && ctx.Err() == nil {
						t.Errorf("reconciliation: %v", err)
						return
					}
					stats.reconciles++
					stats.maxReconcile = max(stats.maxReconcile, time.Since(start))
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()
	samples := map[string][]time.Duration{}
	for i := 0; i < 300; i++ {
		for _, kind := range []string{"manifests", "attention"} {
			start := time.Now()
			if kind == "manifests" {
				_, err = server.database.ListManifests()
			} else {
				_, err = server.projectedActionabilitySnapshot(ctx, "", ActionabilityQueueOptions{})
			}
			if err != nil {
				t.Fatal(err)
			}
			samples[kind] = append(samples[kind], time.Since(start))
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	<-done
	t.Logf("writes=%d max_write=%s reconciles=%d max_reconcile=%s", stats.writes, stats.maxWrite, stats.reconciles, stats.maxReconcile)
	if stats.writes < 14 || stats.reconciles == 0 {
		t.Fatal("load writer or reconciliation did not run")
	}
	for kind, values := range samples {
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		encoded, _ := json.Marshal(map[string]any{"stage": kind, "samples": len(values), "p50": values[149].String(), "p95": values[284].String(), "p99": values[296].String(), "max": values[299].String()})
		t.Log(string(encoded))
	}
}
