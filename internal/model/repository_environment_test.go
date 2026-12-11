package model

import (
	"reflect"
	"testing"
)

func TestMergeEnvKeepsOrder(t *testing.T) {
	before := []EnvVar{{Key: "A", Value: "1"}, {Key: "B", Value: "2"}, {Key: "C", Value: "3"}}
	after := MergeEnv(before, []EnvVar{{Key: "B", Value: "two"}, {Key: "D", Value: "4"}}, []string{"A"})
	if want := []EnvVar{{Key: "B", Value: "two"}, {Key: "C", Value: "3"}, {Key: "D", Value: "4"}}; !reflect.DeepEqual(after, want) {
		t.Fatal(after)
	}
	if changes := EnvChanges(before, after); !reflect.DeepEqual(changes, []string{"B", "D", "A"}) {
		t.Fatal(changes)
	}
	if changes := EnvChanges(before, []EnvVar{{Key: "C", Value: "3"}, {Key: "B", Value: "2"}, {Key: "A", Value: "1"}}); len(changes) != 0 {
		t.Fatal("a reordering changed", changes)
	}
}

// A variable that refers to a stored secret holds its name, never a value;
// turning a value into a reference, or back, is a change.
func TestEnvSecretReferences(t *testing.T) {
	ref := []EnvVar{{Key: "GH_TOKEN", Secret: "github"}, {Key: "PORT", Value: "8080"}}
	if err := ValidEnv(ref); err != nil {
		t.Fatal(err)
	}
	if got := SecretRefs(ref); !reflect.DeepEqual(got, map[string]string{"GH_TOKEN": "github"}) {
		t.Fatal(got)
	}
	for _, bad := range [][]EnvVar{{{Key: "A", Value: "v", Secret: "s"}}, {{Key: "A", Secret: "../x"}}, {{Key: "A", Secret: "Upper"}}} {
		if err := ValidEnv(bad); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	plain := []EnvVar{{Key: "GH_TOKEN", Value: "x"}}
	merged := MergeEnv(plain, []EnvVar{{Key: "GH_TOKEN", Secret: "github"}}, nil)
	if !reflect.DeepEqual(merged, []EnvVar{{Key: "GH_TOKEN", Secret: "github"}}) {
		t.Fatal(merged)
	}
	if changes := EnvChanges(plain, merged); !reflect.DeepEqual(changes, []string{"GH_TOKEN"}) {
		t.Fatal(changes)
	}
}
