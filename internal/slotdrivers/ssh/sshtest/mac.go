package sshtest

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/regb/workitem/internal/process"
)

// MacName asks, in LiveVariable, for the tests of the ssh slot driver on the
// Mac they run on instead of a container: over an sshd of the test's own,
// which needs no Remote Login and serves this user alone, with a home of the
// test's.
const MacName = "ssh-mac"

// startMac serves this Mac to the test, until it ends.
func startMac(t testing.TB) *Machine {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skipf("%s=%s needs a Mac", LiveVariable, MacName)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// Short: the slots' sockets are under it.
	dir := "/private/tmp/wi-" + strings.ToLower(rand.Text()[:6])
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m := &Machine{User: me.Username, Home: filepath.Join(dir, "h"), OS: "darwin", Arch: runtime.GOARCH, IdentityFile: filepath.Join(dir, "id"), KnownHosts: filepath.Join(dir, "known_hosts")}
	if err := os.MkdirAll(filepath.Join(m.Home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	hostKey := filepath.Join(dir, "host")
	for _, key := range []string{m.IdentityFile, hostKey} {
		command(t, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "wi-sshtest", "-f", key)
	}
	write := func(path, text string) {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	write(filepath.Join(m.Home, ".ssh", "authorized_keys"), read(m.IdentityFile+".pub")+"\n")
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	_, port, _ := net.SplitHostPort(address)
	_ = free.Close()
	config := filepath.Join(dir, "sshd_config")
	write(config, fmt.Sprintf(`ListenAddress 127.0.0.1
Port %s
HostKey %s
PidFile none
AuthorizedKeysFile %s
AllowUsers %s
UsePAM no
PasswordAuthentication no
KbdInteractiveAuthentication no
StrictModes no
MaxStartups 100
SetEnv HOME=%s PATH=%s
`, port, hostKey, filepath.Join(m.Home, ".ssh", "authorized_keys"), m.User, m.Home, os.Getenv("PATH")))
	log := filepath.Join(dir, "sshd.log")
	server := exec.Command("/usr/sbin/sshd", "-D", "-f", config, "-E", log)
	server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = server.Process.Kill()
		_ = server.Wait()
		endMac(dir)
		if t.Failed() {
			said, _ := os.ReadFile(log)
			t.Logf("sshd: %s", said)
		}
	})
	if err := waitForServer(address, func() []byte { said, _ := os.ReadFile(log); return said }); err != nil {
		t.Fatal(err)
	}
	m.serve(t, address, read(hostKey+".pub"))
	return m
}

// endMac ends what a test's slots left running on this Mac.
func endMac(dir string) {
	inspector := process.New()
	table, err := inspector.List()
	if err != nil {
		return
	}
	for pid := range table {
		if slot, err := inspector.EnvironmentVariable(pid, "WI_SLOT_DIR"); err == nil && strings.HasPrefix(slot, dir+"/") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// Run runs a shell script on the machine as its user, without SSH, and
// returns what it printed.
func (m *Machine) Run(t testing.TB, script string) string {
	t.Helper()
	if m.Container != "" {
		return command(t, "docker", "exec", "--user", m.User, "--env", "HOME="+m.Home, m.Container, "/bin/sh", "-c", script)
	}
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", script)
	cmd.Dir, cmd.Env = m.Home, append(os.Environ(), "HOME="+m.Home)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v: %s", script, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// Processes are the command lines of the machine's processes that hold
// text, one a line.
func (m *Machine) Processes(t testing.TB, text string) string {
	t.Helper()
	list := "ps -o args"
	if m.OS == "darwin" {
		list = "ps -axww -o command="
	}
	var found []string
	for _, line := range strings.Split(m.Run(t, list), "\n") {
		if strings.Contains(line, text) {
			found = append(found, strings.TrimSpace(line))
		}
	}
	return strings.Join(found, "\n")
}

// Setsid is a command line's start that runs the rest in a session of its
// own, on the machine.
func (m *Machine) Setsid() string {
	if m.OS == "darwin" {
		return `/usr/bin/perl -MPOSIX -e 'fork and exit; POSIX::setsid(); exec @ARGV or die' `
	}
	return "setsid "
}
