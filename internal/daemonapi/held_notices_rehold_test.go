package daemonapi

import (
	"errors"
	"testing"
	"time"

	driver "github.com/regb/workitem/agentdriver/protocol"
)

// A notice whose delivery failed is held again, for the next delivery, unless
// a newer one from the same sender is held meanwhile. One that keeps failing is
// tried less often, and dropped only after a day. An agent at work is no
// failure.
func TestFailedNoticeDeliveriesAreHeldAgain(t *testing.T) {
	s, owner, child, _ := authorizationFixture(t)
	failure := errors.New("delivery failed")
	notice := heldNotice{Receiver: owner, Sender: child, Kind: "access", EventID: "e1", Turns: 1, Text: "first", HeldAt: time.Now().UTC()}
	held := func() []heldNotice {
		t.Helper()
		out, err := s.heldFor(owner)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	s.rehold(notice, failure)
	if got := held(); len(got) != 1 || got[0].Text != "first" || got[0].Attempts != 1 || got[0].followUp {
		t.Fatalf("after one failure: %+v", got)
	}

	// A newer notice held meanwhile is kept.
	newer := notice
	newer.EventID, newer.Text, newer.Attempts = "e2", "newer", 0
	s.rehold(newer, failure)
	if got := held(); len(got) != 1 || got[0].Text != "first" {
		t.Fatalf("a held notice was replaced: %+v", got)
	}

	// It then speaks for the turns of both.
	for _, turn := range []heldNotice{{EventID: "t2", Turns: 1}, {EventID: "t1", Turns: 2}} {
		turn.Receiver, turn.Sender, turn.Kind = owner, child, "settled"
		s.rehold(turn, failure)
	}
	if turns, _, err := s.takeHeld(heldKey(owner, child)); err != nil || turns.EventID != "t2" || turns.Turns != 3 {
		t.Fatalf("turns held twice: %+v, %v", turns, err)
	}

	again := func(current heldNotice, cause error) []heldNotice {
		t.Helper()
		if err := s.deleteHeld(current); err != nil {
			t.Fatal(err)
		}
		s.rehold(current, cause)
		return held()
	}
	for range 2 * maxNoticeAttempts {
		got := again(held()[0], driver.NotIdle("busy"))
		if len(got) != 1 || got[0].Attempts != 1 || !got[0].RetryAt.IsZero() {
			t.Fatalf("a busy agent counted as a failure: %+v", got)
		}
	}
	for range 2 * maxNoticeAttempts {
		if got := again(held()[0], failure); len(got) != 1 {
			t.Fatalf("a failing notice was dropped: %+v", got)
		}
	}
	current := held()[0]
	if wait := time.Until(current.RetryAt); wait <= time.Minute || wait > maxNoticeWait {
		t.Fatalf("a failing notice is tried again in %s", wait)
	}
	current.HeldAt = time.Now().UTC().Add(-maxNoticeAge)
	if got := again(current, failure); len(got) != 0 {
		t.Fatalf("a notice failing for a day was kept: %+v", got)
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
