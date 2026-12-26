package sandbox

import (
	"fmt"
	"sort"
	"strings"
)

// SandboxExec is macOS's Seatbelt front end. Apple marks it deprecated; it
// works on macOS 27.
const SandboxExec = "/usr/bin/sandbox-exec"

// seatbeltSystemRead is what every process needs to start on macOS: the
// literal root (dyld aborts without it), the system's libraries, data and
// configuration, and the root's links into /private, so that a granted
// path named through /tmp or /var resolves. None of it is a user's.
var seatbeltSystemRead = []Path{
	{Path: "/tmp"}, {Path: "/var"}, {Path: "/etc"},
	{Path: "/System", Dir: true}, {Path: "/usr/lib", Dir: true}, {Path: "/usr/share", Dir: true},
	{Path: "/private/etc", Dir: true}, {Path: "/private/var/db/timezone", Dir: true},
	{Path: "/private/var/select", Dir: true}, {Path: "/Library/Apple", Dir: true},
	{Path: "/dev/random"}, {Path: "/dev/urandom"}, {Path: "/dev/fd", Dir: true},
}

// seatbeltServices are the Mach services a sandbox may look up: user and
// group names, change notifications. The Keychain's (SecurityServer) is not
// among them.
var seatbeltServices = []string{"com.apple.system.opendirectoryd.libinfo", "com.apple.system.notification_center"}

// seatbeltNetworkServices resolve names and check certificates.
var seatbeltNetworkServices = []string{"com.apple.dnssd.service", "com.apple.trustd.agent", "com.apple.trustd", "com.apple.SystemConfiguration.configd"}

// SeatbeltProfile renders a policy in Seatbelt's profile language. Rules
// are matched last to first, so the denials come at the end.
func SeatbeltProfile(p Policy) string {
	var b strings.Builder
	rule := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	rule("(version 1)")
	rule("(deny default)")
	rule("(allow file-read* (literal \"/\")%s)", filters(seatbeltSystemRead))
	rule("(allow file-read* file-write-data file-ioctl (literal \"/dev/null\") (literal \"/dev/zero\") (literal \"/dev/tty\"))")
	metadata := map[string]bool{}
	for _, path := range p.allPaths() {
		for _, dir := range ancestors(path) {
			metadata[dir] = true
		}
	}
	if len(metadata) > 0 {
		rule("(allow file-read-metadata%s)", literals(sortedKeys(metadata)))
	}
	rule("(allow process-fork)")
	rule("(allow signal (target same-sandbox))")
	rule("(allow process-info* (target same-sandbox))")
	rule("(allow sysctl-read)")
	// Bun and Node look up hw.* and kern.* values in a way Seatbelt counts
	// as a write; the kernel still refuses an unprivileged change.
	rule("(allow sysctl-write (sysctl-name-prefix \"hw.\") (sysctl-name-prefix \"kern.\"))")
	rule("(allow mach-lookup%s)", globalNames(seatbeltServices))
	rule("(allow ipc-posix-shm-read-data ipc-posix-shm-read-metadata (ipc-posix-name \"apple.shm.notification_center\"))")

	rule("; The slot.")
	rule("(allow file-read* file-write* (subpath %s))", quote(p.Root))
	rule("(allow network-bind network-inbound network-outbound (subpath %s))", quote(p.Root))
	if p.ExecRoot {
		rule("(allow process-exec (subpath %s))", quote(p.Root))
	}
	if p.Bin != "" {
		rule("(allow file-read* (subpath %s))", quote(p.Bin))
	}
	if exec := p.execPaths(); len(exec) > 0 {
		rule("; Executables and what they load.")
		rule("(allow file-read* process-exec%s)", filters(exec))
	}
	if links := p.links(); len(links) > 0 {
		rule("(allow file-read*%s)", literals(links))
	}
	if len(p.Read) > 0 {
		rule("(allow file-read*%s)", filters(p.Read))
	}
	if len(p.Write) > 0 {
		rule("(allow file-read* file-write*%s)", filters(p.Write))
	}
	for _, socket := range p.Connect {
		rule("(allow file-read* network-outbound (literal %s))", quote(socket))
	}
	for _, dir := range p.Listen {
		rule("(allow file-read* file-write* network-bind network-inbound network-outbound (subpath %s))", quote(dir))
	}
	// Trusted code on the host reads and writes the host paths an exec may
	// write (an agent's conversation and log, its socket directory, a
	// profile's write paths). A link planted there would point it at any
	// host file, so none may be made: no symbolic link created or renamed
	// into them, no hard link. A directory renamed into a granted directory
	// can still hold links; wi's own readers open those paths without
	// following any.
	if guarded := p.writableHostPaths(); len(guarded) > 0 {
		rule("; No links in granted host paths.")
		for _, path := range guarded {
			rule("(deny file-write-create (require-all%s (vnode-type SYMLINK)))", filters([]Path{path}))
		}
		rule("(deny file-link%s)", filters(guarded))
	}
	switch p.Network {
	case NetworkHTTPS, NetworkOutbound:
		rule("; Network: %s.", p.Network)
		rule("(allow network-outbound (literal \"/private/var/run/mDNSResponder\"))")
		rule("(allow mach-lookup%s)", globalNames(seatbeltNetworkServices))
		rule("(allow system-socket)")
		if p.Network == NetworkHTTPS {
			rule("(allow network-outbound (remote tcp \"*:443\"))")
		} else {
			rule("(allow network-outbound (remote tcp \"*:*\") (remote udp \"*:*\"))")
		}
		rule("(deny network-outbound (remote ip \"localhost:*\"))")
	}
	if p.Localhost {
		rule("; This machine's ports.")
		rule("(allow system-socket)")
		rule("(allow network-bind network-inbound (local ip \"localhost:*\"))")
		rule("(allow network-outbound (remote ip \"localhost:*\"))")
	}
	if p.Terminals {
		rule("(allow pseudo-tty)")
		rule("(allow file-read* file-write* file-ioctl (literal \"/dev/ptmx\") (regex #\"^/dev/ttys[0-9]+$\"))")
		if len(p.DenyTerminals) > 0 {
			denied := append([]string(nil), p.DenyTerminals...)
			sort.Strings(denied)
			rule("(deny file-read* file-write* file-ioctl%s)", literals(denied))
		}
	}
	if len(p.OwnTerminals) > 0 {
		own := append([]string(nil), p.OwnTerminals...)
		sort.Strings(own)
		rule("; The terminal the exec was started in.")
		rule("(allow file-read* file-write* file-ioctl%s)", literals(own))
	}
	return b.String()
}

// writableHostPaths are the granted paths outside the slot an exec may
// create files in.
func (p Policy) writableHostPaths() []Path {
	out := append([]Path(nil), p.Write...)
	for _, dir := range p.Listen {
		out = append(out, Path{Path: dir, Dir: true})
	}
	return dedupe(out)
}

// allPaths lists every granted path, for their ancestors' metadata.
func (p Policy) allPaths() []string {
	out := []string{p.Root}
	if p.Bin != "" {
		out = append(out, p.Bin)
	}
	for _, list := range [][]Path{p.execPaths(), p.Read, p.Write} {
		for _, path := range list {
			out = append(out, path.Path)
		}
	}
	out = append(out, p.links()...)
	out = append(out, p.Connect...)
	return append(out, p.Listen...)
}

func filters(paths []Path) string {
	var b strings.Builder
	for _, path := range paths {
		if path.Dir {
			fmt.Fprintf(&b, " (subpath %s)", quote(path.Path))
		} else {
			fmt.Fprintf(&b, " (literal %s)", quote(path.Path))
		}
	}
	return b.String()
}

func literals(paths []string) string {
	var b strings.Builder
	for _, path := range paths {
		fmt.Fprintf(&b, " (literal %s)", quote(path))
	}
	return b.String()
}

func globalNames(names []string) string {
	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, " (global-name %s)", quote(name))
	}
	return b.String()
}

// quote writes a profile string literal.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// seatbeltCommand wraps argv in sandbox-exec.
func seatbeltCommand(p Policy, argv []string, argv0 string, shell string) []string {
	command := []string{SandboxExec, "-p", SeatbeltProfile(p)}
	if argv0 != "" && shell != "" {
		// sandbox-exec cannot name argv[0] apart from the executable; a
		// shell's exec -a can.
		return append(append(command, shell, "-c", `exec -a "$0" "$@"`, argv0), argv...)
	}
	return append(command, argv...)
}
