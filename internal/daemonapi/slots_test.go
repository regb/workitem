package daemonapi

import (
	"testing"

	"github.com/regb/workitem/internal/model"
)

func TestCheckoutRenderingUsesSlotIdentityWithoutInspectingFiles(t *testing.T) {
	absent := checkout(model.Checkout{})
	if absent.Claim != nil {
		t.Fatalf("absent checkout=%+v", absent)
	}
	m := model.Checkout{
		Specification:   model.CheckoutSpecification{Kind: model.WorkspaceKindManagedSlot, Branch: "wi/item", Executor: model.ExecutorLocal},
		ClaimGeneration: 2,
		Claim:           &model.WorkspaceClaim{ID: "claim", Generation: 2, Slot: "slot-1", Executor: model.ExecutorLocal, Path: "/unavailable/checkout"},
	}
	got := checkout(m)
	if got.Claim == nil || got.Claim.Path != "/unavailable/checkout" || got.Claim.Id != "claim" || got.Claim.Generation != 2 || got.Claim.Slot != "slot-1" {
		t.Fatalf("checkout=%+v", got)
	}
	if got.Branch != "wi/item" || got.Kind != model.WorkspaceKindManagedSlot || got.Executor != model.ExecutorLocal {
		t.Fatalf("checkout=%+v", got)
	}
}
