package workspace

import (
	"strings"
	"testing"

	"github.com/regb/workitem/internal/model"
)

// Collection destroys a slot outside the slot-assignment lock; until it ends,
// a claim reserving that slot is refused rather than given a slot being
// destroyed.
func TestClaimRefusesASlotBeingCollected(t *testing.T) {
	placement := &model.Placement{SlotID: "wi-collected"}
	if err := refuseCollecting(placement); err != nil {
		t.Fatal(err)
	}
	done := BeginCollect("wi-collected")
	err := refuseCollecting(placement)
	if err == nil || !strings.Contains(err.Error(), "being collected") {
		t.Fatalf("claim during collection: %v", err)
	}
	if err := refuseCollecting(&model.Placement{SlotID: "wi-other"}); err != nil {
		t.Fatalf("another slot: %v", err)
	}
	done()
	if err := refuseCollecting(placement); err != nil {
		t.Fatalf("after collection: %v", err)
	}
	if err := refuseCollecting(nil); err != nil {
		t.Fatal(err)
	}
}
