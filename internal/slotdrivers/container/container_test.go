package container

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/slotdrivers/posixslot"
	"github.com/regb/workitem/internal/testutil"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/slotdrivertest"
)

// serveVariable makes the test binary serve one operation of the named
// driver, as wi runs a slot driver.
const serveVariable = "WI_TEST_CONTAINER_SLOT_SERVE"

// liveVariable names the engines whose real CLI the conformance tests run,
// comma-separated (docker, apple): they start containers and VMs, so they
// run only when asked.
const liveVariable = "SLOTDRIVER_LIVE"

// imageVariable names the image the conformance tests run; alpine by
// default.
const imageVariable = "SLOTDRIVER_LIVE_IMAGE"

func TestMain(m *testing.M) {
	if name := os.Getenv(serveVariable); name != "" {
		d, _ := New(name)
		slotprotocol.Main(context.Background(), d, os.Args[len(os.Args)-1:])
	}
	// The tests' isolation replaces HOME, and with it the Docker CLI's
	// context: its endpoint is read before, for the isolated tests.
	liveEngines = strings.Split(os.Getenv(liveVariable), ",")
	liveImage = os.Getenv(imageVariable)
	dockerHost = os.Getenv(dockerHostVariable)
	if slices.Contains(liveEngines, Docker) && dockerHost == "" {
		dockerHost = os.Getenv("DOCKER_HOST")
		if out, err := exec.Command("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output(); err == nil && dockerHost == "" {
			dockerHost = strings.TrimSpace(string(out))
		}
		_ = os.Setenv(dockerHostVariable, dockerHost)
	}
	os.Exit(testutil.RunIsolatedTests(m.Run))
}

// dockerHostVariable carries Docker's endpoint into the isolated tests.
const dockerHostVariable = "SLOTDRIVER_LIVE_DOCKER_HOST"

var liveEngines []string
var liveImage, dockerHost string

func TestDescriptions(t *testing.T) {
	docker, _ := New(Docker)
	apple, _ := New(Apple)
	if d := docker.Describe(); d.Name != Docker || d.Kind != "container" || d.Capabilities.Isolation != "container" || d.Capabilities.Sockets || !d.Capabilities.TTY {
		t.Fatalf("docker: %+v", d)
	}
	if d := apple.Describe(); d.Name != Apple || d.Kind != "vm" || d.Capabilities.Isolation != "vm" || d.Capabilities.Sockets || !d.Capabilities.Mount {
		t.Fatalf("apple: %+v", d)
	}
	if _, ok := New("podman"); ok {
		t.Fatal("an unknown engine was built in")
	}
}

func TestConfig(t *testing.T) {
	docker, _ := New(Docker)
	apple, _ := New(Apple)
	for _, c := range []struct {
		driver Driver
		config string
		ok     bool
	}{
		{docker, `{"image":"alpine"}`, true},
		{docker, `{"image":"alpine","network":"none","pull":"never","cpus":"2","memory":"2g","user":"1000:1000"}`, true},
		{docker, `{}`, false},
		{docker, `{"image":"alpine","pull":"sometimes"}`, false},
		{docker, `{"image":"--privileged"}`, false},
		{docker, `{"image":"alpine","network":"host\n"}`, false},
		{docker, `{"image":"alpine","network":"host"}`, false},
		{apple, `{"image":"alpine","network":"host"}`, false},
		{docker, `{"image":"alpine","unknown":true}`, false},
		{apple, `{"image":"alpine","network":"none"}`, true},
		{apple, `{"image":"alpine","pull":"always"}`, false},
	} {
		if err := c.driver.ValidateConfig(context.Background(), json.RawMessage(c.config)); (err == nil) != c.ok {
			t.Errorf("%s %s: %v", c.driver.engine.name, c.config, err)
		}
	}
}

func TestPlatform(t *testing.T) {
	for out, want := range map[string]slotprotocol.Platform{"Linux aarch64\n": {OS: "linux", Arch: "arm64"}, "Linux x86_64": {OS: "linux", Arch: "amd64"}} {
		if got, err := posixslot.ParsePlatform(out); err != nil || got != want {
			t.Errorf("%q: %+v %v", out, got, err)
		}
	}
	for _, out := range []string{"Linux", "Linux x/../../../etc/passwd", "../../x aarch64", "Plan9 x86_64", "Linux riscv64"} {
		if got, err := posixslot.ParsePlatform(out); err == nil {
			t.Errorf("%q was accepted as %+v", out, got)
		}
	}
}

// A slot's container is recognized by its labels, and a slot with other
// settings is never adopted.
func TestConfigHashIgnoresTheCLI(t *testing.T) {
	request := slotprotocol.CreateRequest{SlotID: "s", Owner: "o"}
	if configHash(Config{Image: "a", CLI: "/x/docker"}, request) != configHash(Config{Image: "a"}, request) {
		t.Fatal("the CLI's path changed the slot's settings")
	}
	if configHash(Config{Image: "a"}, request) == configHash(Config{Image: "b"}, request) {
		t.Fatal("the image did not change the slot's settings")
	}
}

func live(t *testing.T, name string) {
	t.Helper()
	if !slices.Contains(liveEngines, name) {
		t.Skipf("set %s=%s to run %s containers", liveVariable, name, name)
	}
	cli := map[string]string{Docker: "docker", Apple: "container"}[name]
	if _, err := exec.LookPath(cli); err != nil {
		t.Skipf("%s is not installed", cli)
	}
}

func conformance(t *testing.T, name string) {
	live(t, name)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image := liveImage
	if image == "" {
		image = "alpine"
	}
	config, _ := json.Marshal(Config{Image: image})
	slotdrivertest.Run(t, slotdrivertest.Suite{
		Command: []string{executable},
		Config:  config,
		Env:     environment(name),
	})
}

func TestDockerConformance(t *testing.T) { conformance(t, Docker) }
func TestAppleConformance(t *testing.T)  { conformance(t, Apple) }

// environment is the driver's: the test's, with Docker's endpoint.
func environment(name string) []string {
	env := append(os.Environ(), serveVariable+"="+name)
	if dockerHost != "" {
		env = append(env, "DOCKER_HOST="+dockerHost)
	}
	return env
}

// A slot's user gets the host's Git identity, so commits in the slot (wi's
// own, retaining its changes at close, and the agent's) have an author. The
// image must have Git: set SLOTDRIVER_LIVE_IMAGE to wi's slot image.
func gitIdentity(t *testing.T, name string) {
	live(t, name)
	if liveImage == "" {
		t.Skipf("set %s to an image with Git", imageVariable)
	}
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[user]\n\tname = Slot Test\n\temail = slot-test@example.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	if dockerHost != "" {
		t.Setenv("DOCKER_HOST", dockerHost)
	}
	d, ok := New(name)
	if !ok {
		t.Fatalf("no engine %s", name)
	}
	config, _ := json.Marshal(Config{Image: liveImage})
	ctx := context.Background()
	slot, err := d.Create(ctx, config, slotprotocol.CreateRequest{SlotID: "gitid-" + strings.ToLower(rand.Text()[:10]), Owner: "slot-git-identity-test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Destroy(context.Background(), config, slot.Handle) })
	var h handle
	if err := json.Unmarshal(slot.Handle, &h); err != nil {
		t.Fatal(err)
	}
	parsed, _ := d.parseConfig(config)
	out, err := d.ownExec(ctx, parsed, h, false, `git config --global --get user.name; git config --global --get user.email`)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(strings.TrimSpace(out)); strings.Join(got, " ") != "Slot Test slot-test@example.invalid" {
		t.Fatalf("slot identity = %q", out)
	}
}

func TestDockerGitIdentity(t *testing.T) { gitIdentity(t, Docker) }
func TestAppleGitIdentity(t *testing.T)  { gitIdentity(t, Apple) }
