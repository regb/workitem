package model

import "testing"

func TestPlacementProfileValidation(t *testing.T) {
	good := LocalPlacementProfile()
	good.Name = "development"
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*PlacementProfile){
		func(p *PlacementProfile) { p.Name = "../escape" }, func(p *PlacementProfile) { p.Name = "local" },
		func(p *PlacementProfile) { p.Isolation = "unknown" }, func(p *PlacementProfile) { p.CheckoutMode = "invalid" },
		func(p *PlacementProfile) { p.PassEnvironment = []string{"WI_ID"} },
		func(p *PlacementProfile) { p.PassEnvironment = []string{"A=B"} }, func(p *PlacementProfile) { p.Isolation = "vm" },
	} {
		p := good
		change(&p)
		if p.Validate() == nil {
			t.Errorf("accepted %+v", p)
		}
	}
	if IsolationRank("none") >= IsolationRank("process") || IsolationRank("process") >= IsolationRank("container") || IsolationRank("container") >= IsolationRank("vm") {
		t.Fatal("isolation order")
	}
	if p, ok := (PlacementProfiles{}).Find("local"); !ok || p.Driver != "host" {
		t.Fatal(p, ok)
	}
	for _, id := range []string{"local", "development"} {
		if err := (AccessTarget{Kind: AccessTargetPlacementProfile, ID: id}).Validate(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPlacementProfileWarmLimit(t *testing.T) {
	p := PlacementProfile{Name: "box", Driver: "docker", CheckoutMode: "clone", Isolation: "container"}
	if p.Validate() != nil || p.WarmSlots() != DefaultWarmLimit {
		t.Fatalf("unset: %d", p.WarmSlots())
	}
	for _, limit := range []int{0, 1, MaxPoolLimit} {
		p.WarmLimit = &limit
		if err := p.Validate(); err != nil || p.WarmSlots() != limit {
			t.Fatalf("%d: %v", limit, err)
		}
	}
	for _, limit := range []int{-1, MaxPoolLimit + 1} {
		p.WarmLimit = &limit
		if err := p.Validate(); err == nil {
			t.Fatalf("%d accepted", limit)
		}
	}
}
