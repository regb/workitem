package coordinator

import (
	"context"
	"sync"
	"time"

	"github.com/regb/workitem/internal/model"
)

// ObservationSlot supplies read-only checkout access without coupling the
// coordinator to workspace policy. Snapshot must read HEAD, branch and status
// together, rather than combining separate Git observations.
type ObservationSlot interface {
	Path() string
	HostPath() string
	Ensure(context.Context) error
	Head(context.Context) (string, error)
	Snapshot(context.Context) (head, branch, status string, err error)
}

// StaleObservation is implemented by a slot observed from its latest export
// rather than read: ObservedAt is that export's time, false before any.
type StaleObservation interface {
	ObservedAt(context.Context) (time.Time, bool)
}

type ObservationSlots func(context.Context, model.Manifest) (ObservationSlot, error)

type observationSlots struct {
	sync.RWMutex
	resolve ObservationSlots
}

func (s *observationSlots) get(ctx context.Context, m model.Manifest) (ObservationSlot, error) {
	s.RLock()
	resolve := s.resolve
	s.RUnlock()
	if resolve == nil || m.Checkout.Claim == nil {
		return nil, nil
	}
	return resolve(ctx, m)
}

// SetObservationSlots installs the daemon composition's checkout reader and
// populates checkout observations before the API starts serving. Without a
// reader, runtime observations still work and existing worktree observations stay.
func (s *Server) SetObservationSlots(ctx context.Context, resolve ObservationSlots) error {
	s.observer.slots.Lock()
	s.observer.slots.resolve = resolve
	s.observer.slots.Unlock()
	inspection, err := s.observer.Inspect(ctx, true)
	if err != nil {
		return err
	}
	s.domainMu.LockFor("observation")
	defer s.domainMu.Unlock()
	return s.observer.ReconcileWith(ctx, inspection)
}
