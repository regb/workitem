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
		func(p *PlacementProfile) { p.Reuse = "invalid" }, func(p *PlacementProfile) { p.PassEnvironment = []string{"WI_ID"} },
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
