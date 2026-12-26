package sandbox

// Bubblewrap renders a policy as a mount namespace: nothing of the host's
// file system exists inside except what is bound. Unverified: written and
// unit-tested on macOS, never run on Linux by its author.

// bwrapSystem are bound read-only when present: the system's executables,
// libraries and configuration.
var bwrapSystem = []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32", "/etc"}

// BwrapArgs builds bwrap's arguments for a policy, ending with "--".
// Bubblewrap is found on the daemon's PATH as "bwrap".
//
// Differences from Seatbelt, which these arguments cannot express:
//   - network is all or nothing: https and outbound share the host's
//     network namespace, the host's own addresses included;
//   - localhost has no effect: with a network, the host's ports are
//     reachable; with none, the slot has a loopback of its own;
//   - pseudo-terminals come from a private devpts instance (--dev), so a
//     slot never sees the user's terminals and DenyTerminals is not needed;
//   - executables are bound, not filtered: a bound file may be run.
func BwrapArgs(p Policy, dir, argv0 string, tty bool) []string {
	args := []string{"--die-with-parent", "--unshare-all"}
	if p.Network != NetworkNone {
		args = append(args, "--share-net")
	}
	if !tty {
		// Without a terminal to keep, a new session stops TIOCSTI injection
		// into the caller's terminal.
		args = append(args, "--new-session")
	}
	args = append(args, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp")
	for _, path := range bwrapSystem {
		args = append(args, "--ro-bind-try", path, path)
	}
	for _, path := range p.execPaths() {
		args = append(args, "--ro-bind", path.Path, path.Path)
	}
	// A link an executable is named through shows its target at the
	// link's path.
	for _, link := range p.links() {
		args = append(args, "--ro-bind-try", link, link)
	}
	for _, path := range p.Read {
		args = append(args, "--ro-bind-try", path.Path, path.Path)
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
	if dir != "" {
		args = append(args, "--chdir", dir)
	}
	if argv0 != "" {
		args = append(args, "--argv0", argv0)
	}
	return append(args, "--")
}
