package slotdriver

import (
	"os"
	"strings"
	"testing"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// versionClient reaches a driver that answers describe,
// or refuses it as a driver from before it was answered in any version, and
// repeats the version of every other request in its error.
func versionClient(t *testing.T, name, describe string) Client {
	script := `request=$(cat)
version=$(printf %s "$request" | sed 's/.*"protocol_version":\([0-9]*\).*/\1/')
case $1 in
describe) ` + describe + ` ;;
*) printf '{"protocol_version":%s,"error":"asked in %s"}' "$version" "$version"; exit 1 ;;
esac`
	return Client{Driver: name, Path: "/bin/sh", Args: []string{"-c", script, name + t.Name()}, Env: os.Environ()}
}

func TestSpeaksTheNewestCommonVersion(t *testing.T) {
	describes := func(version, protocols string) string {
		return `printf '{"protocol_version":` + version + `,"description":{"name":"d","capabilities":{"isolation":"none"}` + protocols + `}}'`
	}
	for _, tc := range []struct {
		name, describe, want string
		versions             []int
	}{
		{name: "older driver", versions: []int{3, 4}, describe: describes("3", `,"protocols":[2,3]`), want: "asked in 3"},
		{name: "newer driver", versions: []int{3, 4}, describe: describes("5", `,"protocols":[3,4,5]`), want: "asked in 4"},
		{name: "driver naming none", versions: []int{3, 4}, describe: describes("3", ""), want: "asked in 3"},
		{name: "driver refusing the newest", versions: []int{3, 4}, want: "asked in 3",
			describe: `if [ "$version" = 3 ]; then ` + describes("3", "") + `; else printf '{"protocol_version":3,"error":"incompatible"}'; exit 1; fi`},
		{name: "nothing in common", versions: []int{3, 4}, describe: describes("7", `,"protocols":[6,7]`), want: "speaks protocol [6 7], wi speaks [3 4]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := versionClient(t, "versions", tc.describe)
			before := slotprotocol.Versions
			slotprotocol.Versions = tc.versions
			t.Cleanup(func() { slotprotocol.Versions = before })
			for range 2 {
				if err := c.ValidateConfig(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("got %v, want %q", err, tc.want)
				}
			}
		})
	}
}
