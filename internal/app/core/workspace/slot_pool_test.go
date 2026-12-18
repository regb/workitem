package workspace

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// listingDriver lists fixed slots; nothing else is called.
type listingDriver struct {
	slotprotocol.Driver
	slots []slotprotocol.Slot
}

func (d listingDriver) Describe() slotprotocol.Description {
	return slotprotocol.Description{Name: "listing"}
}
func (d listingDriver) List(context.Context, json.RawMessage, string) ([]slotprotocol.Slot, error) {
	return d.slots, nil
}

type claimsStore struct {
	recordingStore
	items []model.Manifest
}

func (s *claimsStore) ListManifests() ([]model.Manifest, []error) { return s.items, nil }

// A warm slot is chosen only from the claim's pool; one made from other
// settings or an older revision of the claim's environment is retired;
// another pool's is left alone unless the pool limit needs its room.
func TestChooseWarmSlot(t *testing.T) {
	owner := "owner"
	claim := &model.Placement{Profile: "box", Driver: "docker", Config: json.RawMessage(`{"image":"wi-slot"}`), CheckoutMode: "clone"}
	m := model.Manifest{ID: "item", Repository: model.Repository{ID: "repo"}}
	repository := repositoryKey(m.Repository)
	labels := poolLabels(repository, claim, "prod@2", nil)
	slot := func(id string, mutate func(map[string]string)) slotprotocol.Slot {
		l := map[string]string{slotprotocol.LabelOwner: owner, slotprotocol.LabelSlot: id, slotprotocol.LabelRepository: repository}
		for k, v := range labels {
			l[k] = v
		}
		if mutate != nil {
			mutate(l)
		}
		return slotprotocol.Slot{SlotID: id, Handle: json.RawMessage(`{"id":"` + id + `"}`), Labels: l}
	}
	other := poolLabels(repository, claim, "-", nil)
	old := poolLabels(repository, claim, "prod@1", nil)
	changed := poolLabels(repository, &model.Placement{Profile: "box", Driver: "docker", Config: json.RawMessage(`{"image":"other"}`), CheckoutMode: "clone"}, "prod@2", nil)
	slots := []slotprotocol.Slot{
		slot("wi-claimed", nil),
		slot("wi-other-profile", func(l map[string]string) { l[labelProfile] = "elsewhere" }),
		slot("wi-other-env", func(l map[string]string) { l[labelEnvironment], l[labelPool] = "-", other[labelPool] }),
		slot("wi-old-revision", func(l map[string]string) { l[labelEnvironment], l[labelPool] = "prod@1", old[labelPool] }),
		slot("wi-settings", func(l map[string]string) { l[labelSettings], l[labelPool] = changed[labelSettings], changed[labelPool] }),
		slot("wi-match", nil),
	}
	claimed := model.Manifest{ID: "holder", Checkout: model.Checkout{Claim: &model.WorkspaceClaim{Placement: &model.Placement{SlotID: "wi-claimed"}}}}
	s := New(&claimsStore{items: []model.Manifest{claimed}}, fakeGit{}, nil, nil, nil, nil, nil).WithPlacementRegistry(&placement.Registry{Owner: owner})
	backend := &placement.Backend{Native: listingDriver{slots: slots}}
	ids := func(slots []slotprotocol.Slot) []string {
		var out []string
		for _, s := range slots {
			out = append(out, s.SlotID)
		}
		return out
	}
	choice, err := s.chooseWarmSlot(t.Context(), m, model.PlacementProfile{Name: "box"}, backend, labels, "", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if choice.chosen == nil || choice.chosen.SlotID != "wi-match" || !slices.Equal(ids(choice.retire), []string{"wi-old-revision", "wi-settings"}) {
		t.Fatalf("chosen %v, retired %v", choice.chosen, ids(choice.retire))
	}

	// Without a slot of its pool, a claim within the limit leaves other
	// pools' slots alone, evicts them to make room, or is refused.
	backend.Native = listingDriver{slots: slots[:5]}
	for _, tc := range []struct {
		limit, held int
		retire      []string
		refused     bool
	}{
		{limit: 0, held: 5, retire: []string{"wi-old-revision", "wi-settings"}},
		{limit: 3, held: 1, retire: []string{"wi-old-revision", "wi-settings"}},
		{limit: 2, held: 1, retire: []string{"wi-old-revision", "wi-settings", "wi-other-env"}},
		{limit: 1, held: 1, refused: true},
	} {
		choice, err := s.chooseWarmSlot(t.Context(), m, model.PlacementProfile{Name: "box", PoolLimit: tc.limit}, backend, labels, "", tc.held, true)
		if tc.refused {
			if err == nil || !strings.Contains(err.Error(), "pool limit") {
				t.Fatalf("limit %d held %d: %v", tc.limit, tc.held, err)
			}
			continue
		}
		if err != nil || choice.chosen != nil || !slices.Equal(ids(choice.retire), tc.retire) {
			t.Fatalf("limit %d held %d: chosen %v retired %v, %v", tc.limit, tc.held, choice.chosen, ids(choice.retire), err)
		}
	}

	// A slot being collected is never chosen.
	backend.Native = listingDriver{slots: slots}
	done := BeginCollect("wi-match")
	defer done()
	if choice, err := s.chooseWarmSlot(t.Context(), m, model.PlacementProfile{Name: "box"}, backend, labels, "", 0, true); err != nil || choice.chosen != nil {
		t.Fatalf("a slot being collected was chosen: %v %v", choice.chosen, err)
	}
}
