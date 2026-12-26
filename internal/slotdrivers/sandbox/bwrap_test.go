package sandbox

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/slotdrivertest"
)

// requireBwrap skips where bubblewrap cannot make a sandbox. CI, which has
// it, sets WI_REQUIRE_SANDBOX so that a skip there fails.
func requireBwrap(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("bubblewrap is Linux only")
	}
	d := NewBwrap("/tmp")
	raw, _ := json.Marshal(Config{Dir: "/tmp/wi-none"})
	if err := d.ValidateConfig(context.Background(), raw); err != nil {
		if os.Getenv("WI_REQUIRE_SANDBOX") != "" {
			t.Fatal(err)
		}
		t.Skipf("real sandbox unavailable: %v", err)
	}
}

func bwrapSlot(t *testing.T, config Config) (Driver, json.RawMessage, json.RawMessage, string) {
	t.Helper()
	requireBwrap(t)
	config.Dir = filepath.Join(shortDir(t), "slots")
	raw, _ := json.Marshal(config)
	d := NewBwrap(config.Dir)
	slot, err := d.Create(context.Background(), raw, slotprotocol.CreateRequest{SlotID: "s1", Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Destroy(context.Background(), raw, slot.Handle) })
	return d, raw, slot.Handle, slot.Root
}

func TestBwrapConformance(t *testing.T) {
	requireBwrap(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := shortDir(t)
	for _, network := range []string{NetworkNone, NetworkHTTPS} {
		t.Run(network, func(t *testing.T) {
			config, _ := json.Marshal(Config{Dir: filepath.Join(dir, network), Network: network})
			slotdrivertest.Run(t, slotdrivertest.Suite{
				Command: []string{executable}, Config: config, ExecEndsProcesses: true,
				Env: append(os.Environ(), serveVariable+"="+filepath.Join(dir, network)),
			})
		})
	}
}

// TestBwrapEnclosesTheSlot checks the namespaces against the real kernel:
// the slot and what is granted are reachable, the rest does not exist.
func TestBwrapEnclosesTheSlot(t *testing.T) {
	outside := shortDir(t)
	secret, granted, writable := filepath.Join(outside, "secret"), filepath.Join(outside, "granted"), filepath.Join(outside, "writable")
	for _, file := range []string{secret, granted, writable} {
		if err := os.WriteFile(file, []byte("content of "+filepath.Base(file)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d, raw, handle, root := bwrapSlot(t, Config{Network: NetworkNone})
	run := func(script string, grants ...slotprotocol.Grant) (string, int) {
		return execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sh", "-c", script, secret, granted, writable}, Grants: grants})
	}
	grants := []slotprotocol.Grant{{Path: granted, Access: slotprotocol.GrantRead}, {Path: writable, Access: slotprotocol.GrantWrite}}
	if out, code := run(`echo in > "$HOME/file" && cat "$HOME/file" "$1" && printf new > "$2" && id -u`, grants...); code != 0 || out != "in\ncontent of granted"+strconv.Itoa(os.Getuid())+"\n" {
		t.Fatalf("the slot and its grants: %d %q", code, out)
	}
	if data, _ := os.ReadFile(writable); string(data) != "new" {
		t.Errorf("granted file: %q", data)
	}
	if _, err := os.Stat(filepath.Join(root, HomeDir, "file")); err != nil {
		t.Errorf("the slot's home on the host: %v", err)
	}
	for name, script := range map[string]string{
		"an ungranted file":        `cat "$0"`,
		"a read grant written":     `echo x > "$1"`,
		"the system written":       `echo x > /etc/wi-probe || echo x > /usr/wi-probe`,
		"a host process signalled": `kill -0 ` + strconv.Itoa(os.Getpid()),
		"remounting":               `mount -o remount,rw /usr`,
	} {
		if out, code := run(script, grants...); code == 0 {
			t.Errorf("%s: allowed: %q", name, out)
		}
	}
	// Programs of the slot itself run.
	if out, code := run(`printf '#!/bin/sh\necho ran\n' > "$HOME/e" && chmod +x "$HOME/e" && "$HOME/e"`); code != 0 || out != "ran\n" {
		t.Fatalf("a program of the slot: %d %q", code, out)
	}
	t.Setenv("WI_TEST_SECRET_ENV", "leaked")
	if out, _ := run(`env; cat /proc/*/environ`); strings.Contains(out, "leaked") {
		t.Fatal("the caller's environment is in the slot")
	}
}

// A slot has a loopback of its own, on which its own servers work, and
// never the host's unless its profile says so.
func TestBwrapNetwork(t *testing.T) {
	requireBwrap(t)
	host, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	_, port, _ := net.SplitHostPort(host.Addr().String())
	addresses := []string{"127.0.0.1"}
	interfaces, _ := net.InterfaceAddrs()
	for _, address := range interfaces {
		if ip, ok := address.(*net.IPNet); ok && !ip.IP.IsLoopback() && ip.IP.To4() != nil {
			addresses = append(addresses, ip.IP.String())
		}
	}
	const serve = `use IO::Socket::INET; my $s = IO::Socket::INET->new(Listen => 1, LocalAddr => "127.0.0.1", LocalPort => 0) or die "listen: $!"; IO::Socket::INET->new(PeerAddr => "127.0.0.1", PeerPort => $s->sockport) or die "connect: $!"; print "served"`
	const reach = `use IO::Socket::INET; IO::Socket::INET->new(PeerAddr => shift, PeerPort => shift, Timeout => 2) or die "connect: $!"; print "reached"`
	for _, c := range []Config{{Network: NetworkNone}, {Network: NetworkHTTPS}, {Network: NetworkOutbound}, {Network: NetworkHTTPS, Localhost: true}} {
		d, raw, handle, _ := bwrapSlot(t, c)
		if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/usr/bin/perl", "-e", serve}}); code != 0 || out != "served" {
			t.Errorf("%+v: a local server: %d %q", c, code, out)
		}
		for _, address := range addresses {
			if out, code := execIn(t, d, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/usr/bin/perl", "-e", reach, address, port}}); (code == 0) != c.Localhost {
				t.Errorf("%+v: the host at %s: %d %q", c, address, code, out)
			}
		}
	}
}

// Cancelling an exec that keeps the caller's terminal, which is stopped by
// itself, ends what it runs, its network included.
func TestBwrapCancelledExecLeavesNothing(t *testing.T) {
	d, raw, handle, _ := bwrapSlot(t, Config{Network: NetworkHTTPS})
	for _, tty := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		_, _ = d.Exec(ctx, raw, handle, slotprotocol.ExecRequest{Argv: []string{"/bin/sleep", "98765"}, TTY: tty}, slotprotocol.Stdio{})
		cancel()
		time.Sleep(300 * time.Millisecond)
		if out, _ := runPlain("ps", "-eo", "args"); strings.Contains(out, "sleep 98765") {
			t.Errorf("terminal %v: the process outlived its exec:\n%s", tty, out)
		}
	}
}
