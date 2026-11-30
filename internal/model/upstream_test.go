package model

import "testing"

func TestItemUpstreamValidation(t *testing.T) {
	repo := Repository{ID: "repo", IntegrationBranch: "main"}
	a := Manifest{ID: "a", Repository: repo, Checkout: NewCheckout("", "", "a")}
	b := Manifest{ID: "b", Repository: repo, Checkout: NewCheckout("", "", "b")}
	c := Manifest{ID: "c", Repository: Repository{ID: "other"}}
	for _, tc := range []struct {
		name     string
		upstream *ItemUpstream
		items    []Manifest
		want     string
		fail     bool
	}{
		{name: "default", want: "main"},
		{name: "branch", upstream: &ItemUpstream{Branch: "develop"}, want: "develop"},
		{name: "item", upstream: &ItemUpstream{ItemID: "b"}, items: []Manifest{b}, want: "b"},
		{name: "missing", upstream: &ItemUpstream{ItemID: "missing"}, fail: true},
		{name: "other repository", upstream: &ItemUpstream{ItemID: "c"}, items: []Manifest{c}, fail: true},
		{name: "self", upstream: &ItemUpstream{ItemID: "a"}, items: []Manifest{a}, fail: true},
		{name: "both", upstream: &ItemUpstream{ItemID: "b", Branch: "main"}, items: []Manifest{b}, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.Upstream = tc.upstream
			lookup := func(id string) (Manifest, bool) {
				for _, item := range tc.items {
					if item.ID == id {
						return item, true
					}
				}
				return Manifest{}, false
			}
			got, err := UpstreamBranch(a, lookup)
			if (err != nil) != tc.fail || got != tc.want {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
	a.Upstream = &ItemUpstream{ItemID: "b"}
	b.Upstream = &ItemUpstream{ItemID: "a"}
	if _, err := UpstreamBranch(a, func(id string) (Manifest, bool) {
		if id == a.ID {
			return a, true
		}
		if id == b.ID {
			return b, true
		}
		return Manifest{}, false
	}); err == nil {
		t.Fatal("cycle accepted")
	}
}
