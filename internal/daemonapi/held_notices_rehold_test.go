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
