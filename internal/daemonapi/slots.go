package daemonapi

import (
	"context"
	"time"

	"github.com/regb/workitem/internal/app"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// checkoutPath reads slot identity only; resolving a slot does not inspect or
// materialize the checkout, so rendering also works for unavailable paths.
func checkoutPath(checkout model.Checkout) string {
	slot, err := workspacecore.NewSlots(nil, nil).Slot(context.Background(), model.Manifest{Checkout: checkout})
	if err != nil {
		return ""
	}
	return slot.Path()
}
func checkoutHostPath(checkout model.Checkout) string {
	slot, err := workspacecore.NewSlots(nil, nil).Slot(context.Background(), model.Manifest{Checkout: checkout})
	if err != nil {
		return ""
	}
	return slot.HostPath()
}

type observationSlot struct{ workspacecore.Slot }

func (s observationSlot) Head(ctx context.Context) (string, error) {
	return workspacecore.GitOperations(s.Slot).Head(ctx)
}

// observationSlot forwards a clone slot's export time; host slots have none.
type staleObservationSlot struct {
	observationSlot
	stale coordinator.StaleObservation
}

func (s staleObservationSlot) ObservedAt(ctx context.Context) (time.Time, bool) {
	return s.stale.ObservedAt(ctx)
}

func observationSlots(a *app.App) coordinator.ObservationSlots {
	slots := workspacecore.NewSlots(a.Git, a.ResolveItem).WithPlacementRegistry(a.PlacementRegistry)
	return func(ctx context.Context, m model.Manifest) (coordinator.ObservationSlot, error) {
		slot, err := slots.Slot(ctx, m)
		if err != nil {
			return nil, err
		}
		if stale, ok := slot.(coordinator.StaleObservation); ok {
			return staleObservationSlot{observationSlot: observationSlot{Slot: slot}, stale: stale}, nil
		}
		return observationSlot{Slot: slot}, nil
	}
}
