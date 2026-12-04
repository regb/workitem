package app

import (
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
)

// Agents work in the slot's path; tmux, agent supervisors and direnv use the
// host's. The two differ once a slot is not a shared host worktree.
func TestCheckoutPathsSeparateSlotAndHost(t *testing.T) {
	application, _, m := newCoreTestApp(t, time.Now(), model.StateActive, false)
	m.Checkout.Claim.Path, m.Checkout.Claim.HostPath = "/slot/checkout", "/host/checkout"
	m.Checkout.Claim.Placement = &model.Placement{Profile: "elsewhere", Driver: "directory", Kind: "host", Isolation: "none", CheckoutMode: "worktree", Reuse: "none", SlotID: "wi-elsewhere", State: "ready"}
	if got := application.checkoutPath(m); got != "/slot/checkout" {
		t.Fatalf("checkout path %q", got)
	}
	if got := application.checkoutHostPath(m); got != "/host/checkout" {
		t.Fatalf("checkout host path %q", got)
	}
}
