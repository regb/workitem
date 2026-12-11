package model_test

import (
	"testing"
	"time"

	"github.com/regb/workitem/internal/model"
)

func TestParseAccessLevel(t *testing.T) {
	for name, want := range map[string]model.AccessLevel{"view": model.AccessView, "message": model.AccessMessage, "write": model.AccessWrite, " Control ": model.AccessControl, "MANAGE": model.AccessManage} {
		if got, err := model.ParseAccessLevel(name); err != nil || got != want {
			t.Errorf("ParseAccessLevel(%q) = %v, %v; want %v", name, got, err, want)
		}
	}
	for _, name := range []string{"none", "", "admin", "integrate"} {
		if _, err := model.ParseAccessLevel(name); err == nil {
			t.Errorf("ParseAccessLevel(%q) accepted", name)
		}
	}
}

func TestGrantLadder(t *testing.T) {
	levels := []model.AccessLevel{model.AccessView, model.AccessMessage, model.AccessWrite, model.AccessControl, model.AccessManage}
	for i, held := range levels {
		if i > 0 && held <= levels[i-1] {
			t.Fatal("access ladder is not increasing")
		}
		for _, requested := range levels {
			for _, delegated := range []bool{false, true} {
				want := held == model.AccessManage || delegated && requested <= model.AccessMessage && requested <= held
				if got := model.MayGrantAccess(held, requested, delegated); got != want {
					t.Errorf("held %s requested %s delegated %v: %v want %v", held, requested, delegated, got, want)
				}
			}
		}
	}
	for _, invalid := range []model.AccessLevel{model.AccessNone, 3, 4, 5, 99} {
		if model.MayGrantAccess(model.AccessManage, invalid, true) {
			t.Errorf("granted retired or invalid level %v", invalid)
		}
	}
}

func TestTargetAccess(t *testing.T) {
	const item = "01M25KWJPX294GB4MV933SGA1A"
	const repo = "01M25KWJPX294GB4MV933SGA1B"
	subject := model.ItemPrincipal(item)
	branch := model.AccessTarget{Kind: model.AccessTargetBranch, ID: "main", RepositoryID: repo}
	profile := model.AccessTarget{Kind: model.AccessTargetProfile, ID: "pi"}
	entries := []model.AccessEntry{
		{Subject: model.EveryItemPrincipal, Target: branch, Level: model.AccessWrite},
		{Subject: subject, Target: profile, Level: model.AccessControl},
		{Subject: subject, Target: model.AccessTarget{Kind: model.AccessTargetEveryItem}, Level: model.AccessMessage},
	}
	for _, tc := range []struct {
		target model.AccessTarget
		want   model.AccessLevel
	}{
		{branch, model.AccessWrite}, {profile, model.AccessControl},
		{model.AccessTarget{Kind: model.AccessTargetItem, ID: item}, model.AccessMessage},
		{model.AccessTarget{Kind: model.AccessTargetBranch, ID: "other", RepositoryID: repo}, model.AccessNone},
		{model.AccessTarget{Kind: model.AccessTargetBranch, ID: "main", RepositoryID: item}, model.AccessNone},
	} {
		if got := model.TargetAccess(subject, tc.target, entries); got != tc.want {
			t.Errorf("%v: %v want %v", tc.target, got, tc.want)
		}
	}
	if got := model.TargetAccess(model.OperatorUser, branch, entries); got != model.AccessNone {
		t.Errorf("item:* matched person: %v", got)
	}
}

func TestItemAccess(t *testing.T) {
	const (
		root     = "01M25KWJPX294GB4MV933SGA1A"
		child    = "01M25KWJPX294GB4MV933SGA1B"
		grand    = "01M25KWJPX294GB4MV933SGA1C"
		stranger = "01M25KWJPX294GB4MV933SGA1D"
		sibling  = "01M25KWJPX294GB4MV933SGA1E"
		other    = "01M25KWJPX294GB4MV933SGA1F"
		otherSub = "01M25KWJPX294GB4MV933SGA1G"
	)
	items := map[string]model.Manifest{
		root:  {ID: root, Owner: "user:op"},
		child: {ID: child, Owner: model.ItemPrincipal(root)},
		grand: {ID: grand, Owner: model.ItemPrincipal(child)},
		// A sibling of child, and a tree of its own.
		sibling:  {ID: sibling, Owner: model.ItemPrincipal(root)},
		other:    {ID: other, Owner: "user:op"},
		otherSub: {ID: otherSub, Owner: model.ItemPrincipal(other)},
	}
	lookup := func(id string) (model.Manifest, bool) { m, ok := items[id]; return m, ok }
	grants := []model.AccessEntry{
		{Subject: model.ItemPrincipal(stranger), Target: model.AccessTarget{Kind: model.AccessTargetItem, ID: root}, Level: model.AccessView},
		{Subject: model.ItemPrincipal(stranger), Target: model.AccessTarget{Kind: model.AccessTargetItem, ID: root}, Level: model.AccessControl},
		{Subject: model.EveryItemPrincipal, Target: model.AccessTarget{Kind: model.AccessTargetItem, ID: child}, Level: model.AccessMessage},
		{Subject: model.ItemPrincipal(child), Target: model.AccessTarget{Kind: model.AccessTargetEveryItem}, Level: model.AccessControl},
	}
	for _, tc := range []struct {
		name    string
		subject string
		target  string
		entries []model.AccessEntry
		lookup  func(string) (model.Manifest, bool)
		want    model.AccessLevel
	}{
		// Closing and reopening an item are its owner's.
		{"itself", model.ItemPrincipal(root), root, nil, lookup, model.AccessWrite},
		{"itself, granted more", model.ItemPrincipal(root), root, []model.AccessEntry{{Subject: model.ItemPrincipal(root), Target: model.AccessTarget{Kind: model.AccessTargetItem, ID: root}, Level: model.AccessManage}}, lookup, model.AccessManage},
		{"person owner", "user:op", root, nil, lookup, model.AccessManage},
		{"person ancestor", "user:op", grand, nil, lookup, model.AccessManage},
		{"unrelated person", "user:other", grand, nil, lookup, model.AccessNone},
		{"direct delegate", model.ItemPrincipal(root), child, nil, nil, model.AccessManage},
		{"transitive delegate", model.ItemPrincipal(root), grand, nil, lookup, model.AccessManage},
		{"transitive without lookup", model.ItemPrincipal(root), grand, nil, nil, model.AccessNone},
		// A delegation messages its owner, its user, and does no more there.
		{"delegate on its owner", model.ItemPrincipal(child), root, nil, lookup, model.AccessMessage},
		// Siblings are like a person's own items: apart until granted.
		{"delegate on its owner's owner", model.ItemPrincipal(grand), root, nil, lookup, model.AccessNone},
		{"sibling", model.ItemPrincipal(sibling), child, nil, lookup, model.AccessNone},
		{"another tree", model.ItemPrincipal(otherSub), child, nil, lookup, model.AccessNone},
		{"highest matching grant", model.ItemPrincipal(stranger), root, grants, lookup, model.AccessControl},
		{"grant to every item", model.ItemPrincipal(stranger), child, grants, lookup, model.AccessMessage},
		{"grant on every item", model.ItemPrincipal(child), root, grants, lookup, model.AccessControl},
		// Reading an item covers what it delegated, however far down, and
		// a higher grant on it still gives only reading there.
		{"read through the owner chain", model.ItemPrincipal(stranger), grand, grants, lookup, model.AccessView},
		{"read needs the owner chain", model.ItemPrincipal(stranger), grand, grants, nil, model.AccessNone},
		{"a grant on the item itself stands", model.ItemPrincipal(stranger), child, grants, lookup, model.AccessMessage},
		{"no grant", model.ItemPrincipal(stranger), grand, nil, lookup, model.AccessNone},
	} {
		if got := model.ItemAccess(tc.subject, items[tc.target], tc.entries, tc.lookup); got != tc.want {
			t.Errorf("%s: ItemAccess = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// An entry ends at the instant its expiry names; one without an expiry
// never does, and an expiry must come after the grant.
func TestAccessEntryExpiry(t *testing.T) {
	granted := time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)
	ends := granted.Add(time.Hour)
	entry := model.AccessEntry{Subject: "item:01M9K8N51J2RVVWKF0PXF8DSMB", Target: model.AccessTarget{Kind: model.AccessTargetItem, ID: "01M4XFD36PDV1WPW7J72N9EWWM"}, Level: model.AccessMessage, GrantedAt: granted, ExpiresAt: &ends}
	if err := entry.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		at   time.Time
		want bool
	}{{granted, false}, {ends.Add(-time.Nanosecond), false}, {ends, true}, {ends.Add(time.Nanosecond), true}, {granted.Add(-time.Hour), false}} {
		if got := entry.Expired(tt.at); got != tt.want {
			t.Fatalf("expired at %s: %v", tt.at, got)
		}
	}
	// Expiry compares instants, not zones.
	if !entry.Expired(ends.In(time.FixedZone("X", 5*3600))) {
		t.Fatal("expiry depends on the zone")
	}
	forever := entry
	forever.ExpiresAt = nil
	if forever.Expired(granted.AddDate(100, 0, 0)) {
		t.Fatal("an entry without expiry expired")
	}
	for _, bad := range []time.Time{granted, granted.Add(-time.Second), {}} {
		malformed := entry
		malformed.ExpiresAt = &bad
		if malformed.Validate() == nil {
			t.Fatalf("expiry %s accepted for a grant at %s", bad, granted)
		}
	}
}
