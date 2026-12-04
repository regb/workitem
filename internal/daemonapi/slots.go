package daemonapi

import (
	"context"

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

func observationSlots(a *app.App) coordinator.ObservationSlots {
	slots := workspacecore.NewSlots(a.Git, a.ResolveItem).WithPlacementRegistry(a.PlacementRegistry)
	return func(ctx context.Context, m model.Manifest) (coordinator.ObservationSlot, error) {
		slot, err := slots.Slot(ctx, m)
		if err != nil {
			return nil, err
		}
		return observationSlot{Slot: slot}, nil
	}
}
