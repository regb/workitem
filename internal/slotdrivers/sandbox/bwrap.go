package sandbox

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Bubblewrap renders a policy as a mount namespace: nothing of the host's
// file system exists inside except what is bound.

// bwrapSystem are bound read-only when present: the system's executables,
// libraries and configuration.
var bwrapSystem = []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/etc"}

// BwrapArgs builds bwrap's arguments for a policy, ending with "--".
// Bubblewrap is found on the daemon's PATH as "bwrap".
//
// Differences from Seatbelt, which these arguments cannot express:
//   - ports are not filtered: https is outbound. Each exec has a network
//     namespace with a loopback of its own, which pasta (pastaCommand)
//     connects to the outside but not to this host; localhost shares the
//     host's network namespace instead;
//   - pseudo-terminals come from a private devpts instance (--dev), so a
//     slot never sees the user's terminals and DenyTerminals is not needed;
//   - executables are bound, not filtered: a bound file may be run.
func BwrapArgs(p Policy, dir, argv0 string, tty bool) []string {
	args := []string{"--die-with-parent", "--unshare-all"}
	if p.Network != NetworkNone || p.Localhost {
		// The caller's: pasta's, or the host's with localhost.
		args = append(args, "--share-net")
	}
	// Bubblewrap run by root would keep its capabilities.
	args = append(args, "--cap-drop", "ALL")
	if !tty {
		// Without a terminal to keep, a new session stops TIOCSTI injection
		// into the caller's terminal.
		args = append(args, "--new-session")
	}
	args = append(args, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp")
	// A directory is bound with what is under it, links included, on which
	// nothing can be mounted again.
	bound := []string{}
	bind := func(flag, path string) {
		if !slices.ContainsFunc(bound, func(dir string) bool { return within(path, dir) }) {
			args, bound = append(args, flag, path, path), append(bound, path)
		}
	}
	for _, path := range bwrapSystem {
		bind("--ro-bind-try", path)
	}
	for _, path := range p.execPaths() {
		bind("--ro-bind", path.Path)
	}
	// A link an executable is named through shows its target at the
	// link's path.
	for _, link := range p.links() {
		bind("--ro-bind-try", link)
	}
	for _, path := range p.Read {
		bind("--ro-bind-try", path.Path)
	}
	if p.Bin != "" {
		args = append(args, "--ro-bind", p.Bin, p.Bin)
	}
	args = append(args, "--bind", p.Root, p.Root)
	for _, path := range p.Write {
		args = append(args, "--bind-try", path.Path, path.Path)
	}
	for _, socket := range p.Connect {
		args = append(args, "--bind", socket, socket)
	}
	for _, listen := range p.Listen {
		args = append(args, "--bind", listen, listen)
	}
	if p.Names != (NameServers{}) {
		args = append(args, "--ro-bind", p.Names.From, p.Names.At)
	}
	if dir != "" {
		args = append(args, "--chdir", dir)
	}
	if argv0 != "" {
		args = append(args, "--argv0", argv0)
	}
	return append(args, "--")
}

// NameServers is the resolver configuration a slot reads: the file From,
// at the path the system's /etc/resolv.conf leads to.
type NameServers struct{ From, At string }

// resolvConf is the system's resolver configuration, often a link into
// /run, which a slot does not have.
const resolvConf = "/etc/resolv.conf"

// slotNameServer is the address pasta answers name queries at in the slot,
// for the host's own resolver: that one often listens on the host's
// loopback, which the slot does not reach.
const slotNameServer = "169.254.1.1"

// ownNetwork reports a policy whose slot has a network of its own that
// reaches others.
func (p Policy) ownNetwork() bool { return p.Network != NetworkNone && !p.Localhost }

// pastaCommand runs a command in a network namespace of its own, connected
// to the outside by pasta (of passt). Nothing in it reaches this host: its
// loopback is its own, the host's ports are not mapped, and there is no
// route to the host's addresses, which pasta, itself on the host, would
// connect to as to any other. A command whose network cannot be closed this
// way does not start, and cannot open it: it holds no capability.
//
// pasta starts its command with the /proc of the host's process namespace,
// so unshare mounts the command's.
func pastaCommand(pasta, unshare, shell, ip string, host []string) []string {
	const close = `ip=$1; shift
while [ "$1" != -- ]; do
	case $1 in
	*:*) [ ! -s /proc/net/if_inet6 ] || "$ip" -6 route add unreachable "$1/128" || exit 126 ;;
	*) "$ip" route add unreachable "$1/32" || exit 126 ;;
	esac
	shift
done
shift
exec "$@"`
	command := []string{pasta, "--config-net", "--no-map-gw", "--dns-forward", slotNameServer, "-t", "none", "-u", "none", "-T", "none", "-U", "none", "--quiet", "--log-file", "/dev/null", "--", unshare, "--mount-proc", shell, "-c", close, "network", ip}
	return append(append(command, host...), "--")
}

// hostAddresses are this machine's own addresses but its loopback's.
func hostAddresses() ([]string, error) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("list this machine's addresses: %w", err)
	}
	out := []string{}
	for _, address := range addresses {
		if ip, ok := address.(*net.IPNet); ok && !ip.IP.IsLoopback() && !slices.Contains(out, ip.IP.String()) {
			out = append(out, ip.IP.String())
		}
	}
	return out, nil
}

// networkCommand is what bwrap runs under for a policy: pasta, for a slot
// with a network of its own.
func (d Driver) networkCommand(p Policy) ([]string, error) {
	if !p.ownNetwork() {
		return nil, nil
	}
	pasta, err := d.find("pasta")
	if err != nil {
		return nil, fmt.Errorf("a bwrap slot reaches the network through pasta, which is not on PATH: install passt, or set the profile's network to none")
	}
	unshare, err := d.find("unshare")
	if err != nil {
		return nil, fmt.Errorf("a bwrap slot reaches the network through unshare (util-linux): %w", err)
	}
	ip, err := d.find("ip")
	if err != nil {
		return nil, fmt.Errorf("a bwrap slot is kept from this machine's addresses with ip (iproute2): %w", err)
	}
	host, err := hostAddresses()
	if err != nil {
		return nil, err
	}
	return pastaCommand(pasta, unshare, "/bin/sh", ip, host), nil
}

// nameServers writes the resolver configuration of a slot with a network of
// its own into dir, the driver's state. A slot that shares the host's
// network reads the host's.
func nameServers(p Policy, dir string) (NameServers, error) {
	if p.Network == NetworkNone && !p.Localhost {
		return NameServers{}, nil
	}
	at, err := filepath.EvalSymlinks(resolvConf)
	if err != nil {
		// A host without one resolves some other way, or not at all.
		return NameServers{}, nil
	}
	if !p.ownNetwork() {
		return NameServers{From: at, At: at}, nil
	}
	data, err := os.ReadFile(at)
	if err != nil {
		return NameServers{}, fmt.Errorf("read the host's name servers: %w", err)
	}
	lines := []string{"nameserver " + slotNameServer}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "search ") || strings.HasPrefix(line, "options ") {
			lines = append(lines, line)
		}
	}
	from := filepath.Join(dir, "resolv.conf")
	return NameServers{From: from, At: at}, writeFile(from, []byte(strings.Join(lines, "\n")+"\n"))
}

// tryBwrap checks that bubblewrap can make its namespaces here, and pasta
// its network: a kernel or a security module may refuse them to users.
func (d Driver) tryBwrap(ctx context.Context, tool string, p Policy) error {
	command, err := d.networkCommand(p)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	command = append(append(command, tool), "--unshare-all")
	if p.ownNetwork() {
		command = append(command, "--share-net")
	}
	command = append(command, "--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev", "--", "/bin/sh", "-c", ":")
	out, err := exec.CommandContext(ctx, command[0], command[1:]...).CombinedOutput()
	if err == nil {
		return nil
	}
	reason := strings.TrimSpace(string(out))
	if restricted, _ := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns"); strings.TrimSpace(string(restricted)) == "1" {
		return fmt.Errorf("bwrap cannot make a sandbox: AppArmor keeps unprivileged programs from making user namespaces, as Ubuntu does by default. Give bwrap an AppArmor profile that allows userns, or set the sysctl kernel.apparmor_restrict_unprivileged_userns to 0: %s", reason)
	}
	return fmt.Errorf("bwrap cannot make a sandbox: %w: %s", err, reason)
}
