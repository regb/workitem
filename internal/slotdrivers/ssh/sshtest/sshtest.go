// Package sshtest gives tests a machine reached over SSH: a local Docker
// container running sshd, behind a TCP bridge the test can break. It stands
// in for a remote machine and its network.
package sshtest

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// LiveVariable names the slot drivers whose Docker-backed tests run,
// comma-separated: ssh here.
const LiveVariable = "SLOTDRIVER_LIVE"

// ImageVariable names an image to use instead of the harness's own: one
// made from it, with more in it.
const ImageVariable = "SLOTDRIVER_LIVE_SSH_IMAGE"

// dockerHostVariable carries Docker's endpoint into isolated tests.
const dockerHostVariable = "SLOTDRIVER_LIVE_DOCKER_HOST"

// ContainerPrefix starts the names of the harness's containers.
const ContainerPrefix = "wi-sshtest-"

//go:embed Dockerfile start.sh
var files embed.FS

var live []string

// Prepare reads what the harness needs of the caller's environment. Call it
// in TestMain before the tests' isolation replaces HOME, and with it the
// Docker client's context.
func Prepare() {
	live = strings.Split(os.Getenv(LiveVariable), ",")
	if !slices.ContainsFunc([]string{"ssh", "docker", "kubernetes"}, Live) || os.Getenv(dockerHostVariable) != "" {
		return
	}
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		if out, err := exec.Command("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output(); err == nil {
			host = strings.TrimSpace(string(out))
		}
	}
	_ = os.Setenv(dockerHostVariable, host)
}

// Live reports a driver whose Docker-backed tests were asked for.
func Live(name string) bool { return slices.Contains(live, name) }

// RequireDocker skips the test unless name's Docker-backed tests were asked
// for and Docker answers.
func RequireDocker(t testing.TB, name string) {
	t.Helper()
	if !Live(name) {
		t.Skipf("set %s=%s to run the Docker-backed tests of the %s slot driver", LiveVariable, name, name)
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	if out, err := docker(context.Background(), "version", "--format", "{{.Server.Version}}").CombinedOutput(); err != nil {
		t.Skipf("docker does not answer: %s", bytes.TrimSpace(out))
	}
}

// docker prepares the Docker client with the caller's endpoint, whatever the
// test's environment.
func docker(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = os.Environ()
	if host := os.Getenv(dockerHostVariable); host != "" {
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+host)
	}
	return cmd
}

// DockerCommand is docker for other harnesses.
func DockerCommand(ctx context.Context, args ...string) *exec.Cmd { return docker(ctx, args...) }

// Machine is a machine reached over SSH through a bridge.
type Machine struct {
	*Bridge
	// Container is its Docker container; empty for this Mac.
	Container string
	// User and Home are its user and that user's home; OS and Arch its
	// platform, with Go's names.
	User, Home, OS, Arch string
	// IdentityFile and KnownHosts are the client's key and the file that
	// pins the machine's host key.
	IdentityFile, KnownHosts string
}

// Image is the harness's image, for the Docker-backed tests of the slot
// driver name; it skips the test unless they were asked for. The image has
// what a slot needs: a shell, Git, tmux and a user, box.
func Image(t testing.TB, name string) string {
	t.Helper()
	RequireDocker(t, name)
	if image := os.Getenv(ImageVariable); image != "" {
		return image
	}
	return build(t)
}

// Docker runs a docker command and returns its trimmed output.
func Docker(t testing.TB, args ...string) string {
	t.Helper()
	return command(t, "docker", args...)
}

// DockerCLI is an executable that stands in for docker: it reaches the
// caller's endpoint, whatever its own environment, and names the containers
// it runs with prefix and a name of the test's, which are removed when the
// test ends.
func DockerCLI(t testing.TB, prefix string) string {
	t.Helper()
	real, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	prefix += strings.ToLower(rand.Text()[:10]) + "-"
	script := fmt.Sprintf(`#!/bin/sh
DOCKER_HOST='%s'; [ -z "$DOCKER_HOST" ] || export DOCKER_HOST
if [ "$1" = run ]; then
	name=; left=$#
	while [ "$left" -gt 0 ]; do
		arg=$1; shift; left=$((left-1))
		[ -z "$name" ] || arg='%s'$arg
		name=; [ "$arg" != --name ] || name=1
		set -- "$@" "$arg"
	done
fi
exec '%s' "$@"
`, os.Getenv(dockerHostVariable), prefix, real)
	cli := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		out, err := docker(context.Background(), "ps", "--all", "--quiet", "--filter", "name="+prefix).Output()
		if ids := strings.Fields(string(out)); err == nil && len(ids) > 0 {
			_ = docker(context.Background(), append([]string{"rm", "--force"}, ids...)...).Run()
		}
	})
	return cli
}

// Start runs a machine for the test, and removes it when the test ends: a
// container, or this Mac when MacName was asked for.
func Start(t testing.TB) *Machine {
	t.Helper()
	if Live(MacName) {
		return startMac(t)
	}
	image := Image(t, "ssh")
	dir := t.TempDir()
	m := &Machine{Container: ContainerPrefix + strings.ToLower(rand.Text()[:10]), User: "box", Home: "/home/box", OS: "linux", Arch: Arch(t), IdentityFile: filepath.Join(dir, "id"), KnownHosts: filepath.Join(dir, "known_hosts")}
	command(t, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "wi-sshtest", "-f", m.IdentityFile)
	key, err := os.ReadFile(m.IdentityFile + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if out, err := docker(context.Background(), "rm", "--force", m.Container).CombinedOutput(); err != nil {
			t.Errorf("remove %s: %s", m.Container, bytes.TrimSpace(out))
		}
	})
	command(t, "docker", "run", "--detach", "--init=false", "--name", m.Container, "--label", "wi.sshtest=1", "--env", "AUTHORIZED_KEY="+strings.TrimSpace(string(key)), "--publish", "127.0.0.1::22", image)
	address, _, _ := strings.Cut(command(t, "docker", "port", m.Container, "22/tcp"), "\n")
	if err := waitForServer(address, func() []byte {
		out, _ := docker(context.Background(), "logs", m.Container).CombinedOutput()
		return out
	}); err != nil {
		t.Fatal(err)
	}
	m.serve(t, address, command(t, "docker", "exec", m.Container, "cat", "/etc/ssh/ssh_host_ed25519_key.pub"))
	return m
}

// serve puts the bridge before the machine's server and pins its host key.
func (m *Machine) serve(t testing.TB, address, hostKey string) {
	t.Helper()
	var err error
	if m.Bridge, err = NewBridge(address); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Bridge.Close)
	key := strings.Fields(hostKey)
	if err := os.WriteFile(m.KnownHosts, []byte(fmt.Sprintf("[127.0.0.1]:%d %s %s\n", m.Port(), key[0], key[1])), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Config is the ssh driver's settings for the machine. The user's OpenSSH
// configuration plays no part.
func (m *Machine) Config() map[string]any {
	return map[string]any{"host": "127.0.0.1", "port": m.Port(), "user": m.User, "identity_file": m.IdentityFile, "known_hosts": m.KnownHosts, "ssh_config": "/dev/null"}
}

// JSON is Config encoded.
func (m *Machine) JSON() json.RawMessage {
	data, _ := json.Marshal(m.Config())
	return data
}

// Arch is the architecture of Docker's containers, with Go's name.
func Arch(t testing.TB) string {
	t.Helper()
	return command(t, "docker", "version", "--format", "{{.Server.Arch}}")
}

func waitForServer(address string, log func() []byte) error {
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			banner := make([]byte, 4)
			n, _ := conn.Read(banner)
			_ = conn.Close()
			if string(banner[:n]) == "SSH-" {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("sshd does not answer on %s: %s", address, log())
		}
	}
}

// build builds the harness's image, or finds it built.
func build(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"Dockerfile", "start.sh"} {
		data, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const image = "wi-sshtest"
	// Test processes run side by side, and Docker fails one of two builds of
	// the same image at once.
	lock, err := os.OpenFile(filepath.Join(os.TempDir(), "wi-sshtest-build.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	command(t, "docker", "build", "--quiet", "--tag", image, dir)
	return image
}

func command(t testing.TB, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if name == "docker" {
		cmd = docker(ctx, args...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v: %s", name, args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.TrimSpace(stdout.String())
}
