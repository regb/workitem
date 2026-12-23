package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
)

// Only a driver that declares both persistent and stop has its slots reused:
// any other gets a slot of its own for each claim, which carries no pool
// labels, so that its release destroys it.
func TestSlotsAreReusedOnlyWhenPersistentAndStoppable(t *testing.T) {
	for capabilities, want := range map[string]bool{
		`"persistent":true,"stop":true`: true,
		`"persistent":true`:             false,
		`"stop":true`:                   false,
		`"mount":true`:                  false,
	} {
		script := filepath.Join(t.TempDir(), "driver")
		if err := os.WriteFile(script, []byte(`#!/bin/sh
cat >/dev/null
case $1 in
describe) echo '{"protocol_version":3,"description":{"name":"test","kind":"container","capabilities":{"isolation":"none",`+capabilities+`}}}' ;;
*) echo '{"protocol_version":3}' ;;
esac
`), 0o700); err != nil {
			t.Fatal(err)
		}
		s := New(&recordingStore{}, fakeGit{}, nil, nil, nil, nil, nil).WithPlacementRegistry(&placement.Registry{Owner: "owner", Commands: map[string][]string{"test": {script}}, Environment: map[string]string{"PATH": os.Getenv("PATH")}})
		m := model.Manifest{ID: "item", Repository: model.Repository{ID: "repo"}, Checkout: model.Checkout{Claim: &model.WorkspaceClaim{ID: "CLAIM", RepositoryKey: "repo"}}}
		if _, err := s.pinPlacement(t.Context(), &m, model.PlacementProfile{Name: "box", Driver: "test", CheckoutMode: "clone", Isolation: "none"}, 0); err != nil {
			t.Fatalf("%s: %v", capabilities, err)
		}
		if Pooled(m) != want {
			t.Errorf("a driver declaring %s: reusable = %v", capabilities, !want)
		}
		if m.Checkout.Claim.Placement.SlotID != "wi-claim" {
			t.Errorf("%s: slot %s", capabilities, m.Checkout.Claim.Placement.SlotID)
		}
	}
}
