package coordinator

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/regb/workitem/internal/testutil"
	bolt "go.etcd.io/bbolt"
)

func TestProjectedRankingDoesNotWaitForRefreshOrWriter(t *testing.T) {
	root := t.TempDir()
	seedItems(t, root, testManifest(importTestID, "projected", "Projected", time.Now().UTC()))
	server, err := NewServer(root, filepath.Join(testutil.ShortTempDir(t), "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	before, err := server.database.Status()
	if err != nil {
		t.Fatal(err)
	}
	server.domainMu.Lock()
	defer server.domainMu.Unlock()
	// A writer with no mmap growth does not block bbolt readers. In particular,
	// ranking must not start an Update and queue behind this transaction.
	held, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		finished <- server.database.db.Update(func(*bolt.Tx) error { close(held); <-release; return nil })
	}()
	<-held
	defer func() {
		close(release)
		if err := <-finished; err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := server.LocalClient().ActionabilitySnapshot(ctx, ActionabilitySnapshotRequest{ProjectedOnly: true})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("projected ranking queued behind refresh or write transaction")
	}
	after, err := server.database.Status()
	if err != nil {
		t.Fatal(err)
	}
	if before.GlobalSequence != after.GlobalSequence {
		t.Fatal("projected ranking wrote durable events")
	}
}

// This documents why a stage deadline alone could not bound the old path.
func TestRefreshMutexWaitOutlivesDeadline(t *testing.T) {
	server, err := NewServer(t.TempDir(), filepath.Join(testutil.ShortTempDir(t), "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	server.domainMu.Lock()
	done := make(chan struct{})
	go func() { _, _ = server.actionabilitySnapshot(ctx, "", ActionabilityQueueOptions{}); close(done) }()
	<-ctx.Done()
	select {
	case <-done:
		server.domainMu.Unlock()
		t.Fatal("expected refresh to be waiting for domainMu")
	case <-time.After(30 * time.Millisecond):
	}
	server.domainMu.Unlock()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("refresh did not finish after unlock")
	}
}
