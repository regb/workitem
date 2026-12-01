package daemonapi

import (
	"context"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func TestJobListDoesNotWaitForPersistence(t *testing.T) {
	registry := newJobRegistry(t.Context())
	value := &v1.Job{Id: "job", ItemId: "item", State: v1.JobState_JOB_STATE_RUNNING, CreatedAt: stamp(time.Now())}
	job := &jobRun{value: value}
	job.published.Store(value)
	registry.entries[value.Id] = job
	registry.publishLocked()
	registry.mu.Lock()
	defer registry.mu.Unlock()
	job.mu.Lock()
	defer job.mu.Unlock()
	done := make(chan []*v1.Job, 1)
	go func() { done <- registry.list("item", true) }()
	select {
	case rows := <-done:
		if len(rows) != 1 || rows[0].Id != "job" {
			t.Fatal(rows)
		}
		rows[0].ItemId = "mutated"
		if job.published.Load().ItemId != "item" {
			t.Fatal("list returned a mutable published job")
		}
	case <-time.After(time.Second):
		t.Fatal("list waited for a registry or persistence mutex")
	}
}

func TestListManifestLookupUsesRequestSnapshot(t *testing.T) {
	s, owner, child, _ := authorizationFixture(t)
	manifests, err := s.Local.ListManifests(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), manifestsKey{}, manifests)
	// No Local client is available after construction: every ownership lookup
	// in a list must use the same manifests, including the caller's own record.
	lookup := s.manifestLookup(ctx)
	s.Local = nil
	if m, ok := lookup(owner); !ok || m.ID != owner {
		t.Fatal(m, ok)
	}
	if m, ok := lookup(child); !ok || m.OwnerPrincipal() != "item:"+owner {
		t.Fatal(m, ok)
	}
	if _, ok := lookup("missing"); ok {
		t.Fatal("missing ID found")
	}
}
