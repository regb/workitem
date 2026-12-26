package slotprotocol

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestSplitSecrets(t *testing.T) {
	config := json.RawMessage(`{"api_key":{"$secret":"box"},"region":"eu","labels":{"secret":"plain"}}`)
	rest, secrets, err := SplitSecrets(config)
	if err != nil || !reflect.DeepEqual(secrets, map[string]string{"api_key": "box"}) || string(rest) != `{"labels":{"secret":"plain"},"region":"eu"}` {
		t.Fatalf("%s %v %v", rest, secrets, err)
	}
	for _, plain := range []string{``, `null`, `{"a":"$secret"}`} {
		if rest, secrets, err := SplitSecrets(json.RawMessage(plain)); err != nil || len(secrets) != 0 || string(rest) != plain {
			t.Errorf("%s: %s %v %v", plain, rest, secrets, err)
		}
	}
	for _, bad := range []string{`{"a":{"$secret":""}}`, `{"a":{"$secret":3}}`, `{"a":{"$secret":"x","b":1}}`} {
		if _, _, err := SplitSecrets(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestDescriptionValidate(t *testing.T) {
	good := Description{Name: "box", Capabilities: Capabilities{Isolation: "vm"}, Settings: []Setting{{Name: "api_key", Type: TypeString, Secret: true}, {Name: "cpus", Type: TypeInteger}}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for what, settings := range map[string][]Setting{
		"name":        {{Name: "API-KEY", Type: TypeString}},
		"twice":       {{Name: "a", Type: TypeString}, {Name: "a", Type: TypeString}},
		"type":        {{Name: "a", Type: "colour"}},
		"secret list": {{Name: "a", Type: TypeList, Secret: true}},
	} {
		bad := good
		bad.Settings = settings
		if bad.Validate() == nil {
			t.Errorf("%s accepted", what)
		}
	}
}
