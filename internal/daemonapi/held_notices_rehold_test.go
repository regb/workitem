package daemonapi

import (
	"testing"
	"time"
)

// A notice whose delivery failed is held again, for the next delivery, unless
// a newer one from the same sender is held meanwhile; after a few failures it
// is dropped rather than retried forever.
func TestFailedNoticeDeliveriesAreHeldAgain(t *testing.T) {
	s, owner, child, _ := authorizationFixture(t)
	notice := heldNotice{Receiver: owner, Sender: child, Kind: "access", EventID: "e1", Turns: 1, Text: "first", HeldAt: time.Now().UTC()}
	held := func() []heldNotice {
		t.Helper()
		out, err := s.heldFor(owner)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	s.rehold(notice)
	if got := held(); len(got) != 1 || got[0].Text != "first" || got[0].Attempts != 1 || got[0].followUp {
		t.Fatalf("after one failure: %+v", got)
	}

	// A newer notice held meanwhile is kept.
	newer := notice
	newer.EventID, newer.Text, newer.Attempts = "e2", "newer", 0
	s.rehold(newer)
	if got := held(); len(got) != 1 || got[0].Text != "first" {
		t.Fatalf("a held notice was replaced: %+v", got)
	}

	// Failing again and again, it is eventually dropped.
	current := held()[0]
	for range maxNoticeAttempts {
		if err := s.deleteHeld(current); err != nil {
			t.Fatal(err)
		}
		s.rehold(current)
		if got := held(); len(got) == 1 {
			current = got[0]
		} else {
			current = heldNotice{}
			break
		}
	}
	if current.EventID != "" {
		t.Fatalf("a notice failing %d times was kept: %+v", maxNoticeAttempts, current)
	}
}

// A held notice is taken once: two deliveries at once, such as a settle and
// the recheck of a notice held just then, do not both send it.
func TestHeldNoticesAreTakenOnce(t *testing.T) {
	s, owner, child, _ := authorizationFixture(t)
	if err := s.holdNotice(owner, child, "settled", "e1"); err != nil {
		t.Fatal(err)
	}
	key := heldKey(owner, child)
	first, taken, err := s.takeHeld(key)
	if err != nil || !taken || first.EventID != "e1" || first.Turns != 1 {
		t.Fatalf("first take: %+v, %v, %v", first, taken, err)
	}
	if _, taken, err := s.takeHeld(key); err != nil || taken {
		t.Fatalf("a notice was taken twice: %v, %v", taken, err)
	}
}
