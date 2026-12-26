package app

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	"github.com/regb/workitem/internal/slotdrivers/host"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// A claim can reserve the ID of an orphan slot after collection has read the
// claims: with reuse the ID is deterministic and create returns the existing
// slot. Collection reads the claims again and marks the slot under the
// slot-assignment lock, so the claim keeps the slot it reserved.
func TestCollectDoesNotDestroyASlotReservedDuringCollection(t *testing.T) {
	for _, test := range []struct {
		name     string
		labelled bool
	}{{"repository label", true}, {"no repository label", false}} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			application, st, manifest := newCoreTestApp(t, time.Now(), model.StateActive, false)
			application.PlacementRegistry = &placement.Registry{HostDir: t.TempDir(), Owner: "installation"}
			application.LoadPlacementSources = func(context.Context) ([]model.PlacementSource, error) { return nil, nil }
			application.LoadPlacementProfiles = func(context.Context) (model.PlacementProfiles, error) { return model.PlacementProfiles{}, nil }
			key := model.RepositoryKey(manifest.Repository)
			config, _ := json.Marshal(host.Config{Dir: application.PlacementRegistry.HostDir})
			create := func(id string) slotprotocol.Slot {
				labels := map[string]string{}
				if test.labelled {
					labels[slotprotocol.LabelRepository] = key
				}
				slot, err := (host.Driver{}).Create(ctx, config, slotprotocol.CreateRequest{SlotID: id, Owner: "installation", Labels: labels})
				if err != nil {
					t.Fatal(err)
				}
				return slot
			}
			reserved, orphan := create("wi-reserved"), create("wi-orphan")

			// The claim side: holding its repository's lock, it saves the
			// reservation once collection has read the claims, then releases.
			unlock := workspacecore.LockSlotAssignment(key)
			released := make(chan struct{})
			phase := func(name string) {
				if name != "destroying orphan slots" {
					return
				}
				go func() {
					defer close(released)
					time.Sleep(100 * time.Millisecond)
					manifest.Checkout.Claim.Placement = &model.Placement{Profile: "reused", Driver: "directory", Isolation: "none", DriverIsolation: "none", CheckoutMode: "worktree", SlotID: reserved.SlotID, State: "creating"}
					if err := st.SaveManifest(ctx, manifest); err != nil {
						t.Error(err)
					}
					unlock()
				}()
			}
			destroyed, warnings, err := application.CollectPlacementSlots(ctx, CollectOptions{}, io.Discard, phase)
			<-released
			if err != nil || len(warnings) != 0 {
				t.Fatal(err, warnings)
			}
			if len(destroyed) != 1 || destroyed[0] != orphan.SlotID {
				t.Fatalf("destroyed %v, want only %s", destroyed, orphan.SlotID)
			}
			status, err := (host.Driver{}).Status(ctx, config, reserved.Handle)
			if err != nil || status.State != slotprotocol.StateRunning {
				t.Fatalf("reserved slot: %+v %v", status, err)
			}
		})
	}
}
