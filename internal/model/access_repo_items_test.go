package model

import "testing"

// An every-item entry scoped to a repository applies to that repository's
// items only; an unscoped one to every item.
func TestEveryItemEntriesScopedToARepository(t *testing.T) {
	planner := ItemPrincipal("01M8000000000000000000000A")
	scoped := AccessEntry{Subject: planner, Target: AccessTarget{Kind: AccessTargetEveryItem, RepositoryID: "01M8000000000000000000000R"}, Level: AccessControl}
	everywhere := AccessEntry{Subject: planner, Target: AccessTarget{Kind: AccessTargetEveryItem}, Level: AccessView}
	if err := scoped.Target.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (AccessTarget{Kind: AccessTargetEveryItem, RepositoryID: "not an id"}).Validate(); err == nil {
		t.Fatal("accepted an invalid repository")
	}
	inRepo := ItemTargetAccess(planner, "01M8000000000000000000000I", "01M8000000000000000000000R", []AccessEntry{scoped, everywhere})
	elsewhere := ItemTargetAccess(planner, "01M8000000000000000000000J", "01M8000000000000000000000S", []AccessEntry{scoped, everywhere})
	if inRepo != AccessControl || elsewhere != AccessView {
		t.Fatalf("in the repository %s, elsewhere %s", inRepo, elsewhere)
	}
	if got := ItemTargetAccess(ItemPrincipal("01M8000000000000000000000B"), "01M8000000000000000000000I", "01M8000000000000000000000R", []AccessEntry{scoped}); got != AccessNone {
		t.Fatalf("another subject got %s", got)
	}
	// A scoped entry does not match through the repository-blind check.
	if scoped.Matches(planner, AccessTarget{Kind: AccessTargetItem, ID: "01M8000000000000000000000I"}) {
		t.Fatal("scoped entry matched without the item's repository")
	}
}
