package placement

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/slotdrivers/container"
	"github.com/regb/workitem/internal/slotdrivers/directory"
	"github.com/regb/workitem/internal/slotdrivers/host"
	"github.com/regb/workitem/internal/slotdrivers/kubernetes"
	"github.com/regb/workitem/internal/slotdrivers/sandbox"
	"github.com/regb/workitem/internal/slotdrivers/ssh"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// allDrivers are wi's own drivers on every platform, and the test driver.
func allDrivers() map[string]slotprotocol.Driver {
	docker, _ := container.New(container.Docker)
	apple, _ := container.New(container.Apple)
	return map[string]slotprotocol.Driver{
		"host": host.Driver{}, "directory": directory.Driver{},
		sandbox.Seatbelt: sandbox.NewSeatbelt(""), sandbox.Bwrap: sandbox.NewBwrap(""),
		container.Docker: docker, container.Apple: apple, ssh.Name: ssh.Driver{}, kubernetes.Name: kubernetes.Driver{},
	}
}

// What wi does with a slot follows from what its driver declares: each
// driver gets the behaviour its kind once named.
func TestCapabilitiesDecideHowEachDriverIsUsed(t *testing.T) {
	type use struct{ sandbox, relayed, enclosed, reused bool }
	want := map[string]use{
		"host":           {reused: true},
		"directory":      {reused: true},
		sandbox.Seatbelt: {sandbox: true, enclosed: true, reused: true},
		sandbox.Bwrap:    {sandbox: true, enclosed: true, reused: true},
		container.Docker: {relayed: true, enclosed: true, reused: true},
		container.Apple:  {relayed: true, enclosed: true, reused: true},
		ssh.Name:         {relayed: true, enclosed: true, reused: true},
		kubernetes.Name:  {relayed: true, enclosed: true},
	}
	drivers := allDrivers()
	for _, name := range append([]string{"host"}, builtIns...) {
		if _, ok := want[name]; !ok {
			t.Errorf("the built-in driver %s is not covered", name)
		}
	}
	for name, expected := range want {
		c := drivers[name].Describe().Capabilities
		// As a claim pins them.
		p := &model.Placement{Driver: name, DriverIsolation: c.Isolation, Transport: model.TransportDirect}
		if !c.Sockets {
			p.Transport = model.TransportRelayed
		}
		got := use{
			sandbox:  (&Backend{Native: drivers[name]}).sandbox(),
			relayed:  p.Relayed(),
			enclosed: model.WorkspaceClaim{Placement: p}.Enclosed(),
			reused:   c.Reusable(),
		}
		if got != expected {
			t.Errorf("%s: %+v, want %+v", name, got, expected)
		}
	}
}

// Every setting a driver takes is described, with the type it takes.
func TestDriversDescribeTheirSettings(t *testing.T) {
	configs := map[string]any{
		"directory": directory.Config{}, sandbox.Seatbelt: sandbox.Config{}, sandbox.Bwrap: sandbox.Config{},
		container.Docker: container.Config{}, container.Apple: container.Config{}, ssh.Name: ssh.Config{}, kubernetes.Name: kubernetes.Config{},
	}
	kinds := map[reflect.Kind]string{reflect.String: "string", reflect.Int: "integer", reflect.Bool: "boolean", reflect.Slice: "list", reflect.Map: "map"}
	for name, d := range allDrivers() {
		description := d.Describe()
		if err := description.Validate(); err != nil {
			t.Errorf("%s %v", name, err)
		}
		config, ok := configs[name]
		if !ok {
			if len(description.Settings) > 0 {
				t.Errorf("%s takes no settings, and describes %v", name, description.Settings)
			}
			continue
		}
		want, got := map[string]string{}, map[string]string{}
		for _, field := range reflect.VisibleFields(reflect.TypeOf(config)) {
			kind := field.Type
			if kind.Kind() == reflect.Pointer {
				kind = kind.Elem()
			}
			tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			want[tag] = kinds[kind.Kind()]
		}
		if name == container.Apple {
			delete(want, "pull")
		}
		for _, setting := range description.Settings {
			got[setting.Name] = setting.Type
			if setting.Description == "" {
				t.Errorf("%s says nothing of %s", name, setting.Name)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s describes %v, takes %v", name, got, want)
		}
	}
}

// A driver gets the secrets its settings name in its environment on each
// call, and nowhere else: neither the configuration it is sent nor the one a
// claim pins holds more than a name.
func TestDriverSecrets(t *testing.T) {
	root := t.TempDir()
	executable, seen := filepath.Join(root, "driver"), filepath.Join(root, "seen")
	script := `#!/bin/sh
case "$1" in
describe) cat >/dev/null; printf '{"protocol_version":3,"description":{"name":"hosted","capabilities":{"isolation":"vm"},"settings":[{"name":"api_key","type":"string","secret":true},{"name":"region","type":"string"}]}}' ;;
*) { cat; echo; echo "key=$WI_SETTING_API_KEY"; } > "` + seen + `"; printf '{"protocol_version":3}' ;;
esac
`
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	stored := "first"
	r := &Registry{
		Commands:    map[string][]string{"hosted": {executable}},
		Environment: map[string]string{"PATH": os.Getenv("PATH")},
		Secrets: func(names map[string]string) (map[string]string, error) {
			values := map[string]string{}
			for variable, name := range names {
				values[variable] = name + "-" + stored
			}
			return values, nil
		},
	}
	if r.BuiltIn("hosted") || !r.BuiltIn("host") || !r.BuiltIn(ssh.Name) {
		t.Fatal("wi vouches for the wrong drivers")
	}
	profile := model.PlacementProfile{Name: "box", Driver: "hosted", CheckoutMode: "clone", Isolation: "vm", Config: map[string]any{"api_key": slotprotocol.SecretReference("box"), "region": "eu"}}
	backend, _, err := r.Profile(t.Context(), profile)
	if err != nil {
		t.Fatal(err)
	}
	if pinned := string(backend.Config); !strings.Contains(pinned, `"$secret":"box"`) || strings.Contains(pinned, "first") {
		t.Fatalf("a claim would pin %s", pinned)
	}
	if slices.ContainsFunc(backend.Command, func(arg string) bool { return strings.Contains(arg, "first") }) {
		t.Fatalf("the secret is in the command %v", backend.Command)
	}
	// A claim keeps to its name: a secret set again is the one used.
	stored = "second"
	pinned, err := r.Driver("hosted", backend.Config, backend.Command, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := pinned.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(seen)
	request, key, _ := strings.Cut(string(data), "\n")
	var sent slotprotocol.Request
	if err := json.Unmarshal([]byte(request), &sent); err != nil || string(sent.Config) != `{"region":"eu"}` || key != "key=box-second\n" {
		t.Fatalf("the driver got %s", data)
	}

	for what, config := range map[string]map[string]any{
		"is a secret":              {"api_key": "sk-plain"},
		"takes no secret":          {"region": slotprotocol.SecretReference("box")},
		"names the invalid secret": {"api_key": slotprotocol.SecretReference("../box")},
		"does not name one secret": {"api_key": map[string]any{"$secret": ""}},
	} {
		profile.Config = config
		if _, _, err := r.Profile(t.Context(), profile); err == nil || !strings.Contains(err.Error(), what) {
			t.Errorf("%v: got %v, want %q", config, err, what)
		}
	}
}
