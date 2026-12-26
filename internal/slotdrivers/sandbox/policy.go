package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// Policy is what one exec may reach, with every path resolved. It is the
// same for both drivers; each renders it in its own terms.
type Policy struct {
	// Root is the slot's directory: read, write, and Unix sockets.
	Root string
	// ExecRoot lets processes run executables under Root.
	ExecRoot bool
	// Bin is the driver's directory of links on the slot's PATH: read only.
	Bin string
	// Executables may be read and run; Requires of each may be read and run.
	Executables []Executable
	// ToolDirs may be read and run from, with what is under them: the
	// system's and package managers' programs. ToolLinks are the links
	// they are named through.
	ToolDirs  []Path
	ToolLinks []string
	Read      []Path
	Write     []Path
	// Connect are Unix sockets the process may connect to.
	Connect []string
	// Listen are directories where it may create and use Unix sockets.
	Listen []string
	// Network is none, https or outbound.
	Network string
	// Localhost allows serving and reaching ports of this machine.
	Localhost bool
	// Names is the resolver configuration of a bwrap slot.
	Names NameServers
	// Terminals allows creating pseudo-terminals.
	Terminals bool
	// DenyTerminals are terminal devices that existed when the policy was
	// made, the user's own terminals among them: a sandboxed process may
	// not open these.
	DenyTerminals []string
	// OwnTerminals are the terminals the exec was started in, which it may
	// use and open again whether or not it may make terminals.
	OwnTerminals []string
	// Links are symbolic links granted paths are named through: following
	// them is allowed, so a slot may use a path as the profile or wi names
	// it (a CA file under /etc/ssl reached through a Nix profile, say).
	Links []string
}

// Exec runs only what it is allowed: the paths every executable needs.
// links are the symbolic links granted paths and executables are named
// through.
func (p Policy) links() []string {
	seen := map[string]bool{}
	var out []string
	for _, link := range append(append([]string(nil), p.Links...), p.ToolLinks...) {
		if !seen[link] {
			seen[link] = true
			out = append(out, link)
		}
	}
	for _, executable := range p.Executables {
		for _, link := range executable.Links {
			if !seen[link] {
				seen[link] = true
				out = append(out, link)
			}
		}
	}
	return out
}

func (p Policy) execPaths() []Path {
	paths := append([]Path(nil), p.ToolDirs...)
	for _, executable := range p.Executables {
		paths = append(paths, Path{Path: executable.Path})
		paths = append(paths, executable.Requires...)
	}
	return dedupe(paths)
}

// resolveGrant resolves a path for a policy. A missing path is granted as
// it is named, resolved through its existing parent, so a lock file or
// socket created later is covered. A directory is granted with what is
// under it.
func resolveGrant(path string) (Path, error) {
	if !filepath.IsAbs(path) {
		return Path{}, fmt.Errorf("grant path %q is not absolute", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		parent, perr := filepath.EvalSymlinks(filepath.Dir(path))
		if perr != nil {
			return Path{}, fmt.Errorf("grant %s: %w", path, perr)
		}
		return Path{Path: filepath.Join(parent, filepath.Base(path))}, nil
	}
	if err != nil {
		return Path{}, fmt.Errorf("grant %s: %w", path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return Path{}, err
	}
	if resolved == "/" {
		return Path{}, fmt.Errorf("grant %s resolves to the root directory", path)
	}
	return Path{Path: resolved, Dir: info.IsDir()}, nil
}

// buildPolicy assembles one exec's policy. Grants come from wi; the
// configured paths from the profile.
// Pseudo-terminals are allowed only to an exec that asks for them (a TUI
// agent's private tmux) where the profile allows them.
func buildPolicy(config Config, root, bin string, executables []Executable, grants []slotprotocol.Grant, terminals bool) (Policy, error) {
	p := Policy{Root: root, Bin: bin, ExecRoot: config.ExecSlotAllowed(), Localhost: config.Localhost, Executables: executables, Network: config.NetworkRule(), Terminals: terminals && config.TerminalsAllowed()}
	resolveGrant := func(path string) (Path, error) {
		g, err := resolveGrant(path)
		if err != nil {
			return g, err
		}
		// A missing path is reached through its parent's links.
		named := path
		if _, err := os.Lstat(path); err != nil {
			named = filepath.Dir(path)
		}
		links, err := symlinkChain(named)
		if err != nil {
			return g, fmt.Errorf("grant %s: %w", path, err)
		}
		p.Links = append(p.Links, links...)
		return g, nil
	}
	// wi names its grants exactly. They are paths a slot may have written
	// (its conversation directory, its socket directory, a log): one the
	// slot replaced with a link must not grant the link's target on the next
	// exec. Only the directories above, the host's, are resolved; the last
	// component is granted as named, never followed, so a link swapped in
	// later leads only where the policy already allows.
	resolveOwnGrant := func(path string) (Path, error) {
		if !filepath.IsAbs(path) {
			return Path{}, fmt.Errorf("grant path %q is not absolute", path)
		}
		path = filepath.Clean(path)
		info, err := os.Lstat(path)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return Path{}, fmt.Errorf("grant %s is a symbolic link", path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return Path{}, fmt.Errorf("grant %s: %w", path, err)
		}
		parent, perr := filepath.EvalSymlinks(filepath.Dir(path))
		if perr != nil {
			return Path{}, fmt.Errorf("grant %s: %w", path, perr)
		}
		resolved := filepath.Join(parent, filepath.Base(path))
		if resolved == "/" {
			return Path{}, fmt.Errorf("grant %s resolves to the root directory", path)
		}
		links, err := symlinkChain(filepath.Dir(path))
		if err != nil {
			return Path{}, fmt.Errorf("grant %s: %w", path, err)
		}
		p.Links = append(p.Links, links...)
		return Path{Path: resolved, Dir: info != nil && info.IsDir()}, nil
	}
	for _, path := range config.Read {
		g, err := resolveGrant(path)
		if err != nil {
			return p, err
		}
		p.Read = append(p.Read, g)
	}
	for _, target := range config.Home {
		g, err := resolveGrant(target)
		if err != nil {
			return p, err
		}
		p.Read = append(p.Read, g)
	}
	for _, path := range config.Write {
		g, err := resolveGrant(path)
		if err != nil {
			return p, err
		}
		p.Write = append(p.Write, g)
	}
	for _, path := range config.Connect {
		// A socket's server may not run now: then there is nothing to reach.
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		g, err := resolveGrant(path)
		if err != nil {
			return p, err
		}
		if g.Dir {
			return p, fmt.Errorf("connect %s is a directory, not a socket", path)
		}
		p.Connect = append(p.Connect, g.Path)
	}
	for _, grant := range grants {
		if err := grant.Validate(); err != nil {
			return p, err
		}
		if grant.Access == slotprotocol.GrantExecute {
			continue // resolved with the executables
		}
		g, err := resolveOwnGrant(grant.Path)
		if err != nil {
			return p, err
		}
		switch grant.Access {
		case slotprotocol.GrantRead:
			p.Read = append(p.Read, g)
		case slotprotocol.GrantWrite:
			p.Write = append(p.Write, g)
		case slotprotocol.GrantConnect:
			if g.Dir {
				return p, fmt.Errorf("connect grant %s is a directory", grant.Path)
			}
			p.Connect = append(p.Connect, g.Path)
		case slotprotocol.GrantListen:
			if !g.Dir {
				return p, fmt.Errorf("listen grant %s is not a directory", grant.Path)
			}
			p.Listen = append(p.Listen, g.Path)
		}
	}
	p.Read, p.Write = dedupe(p.Read), dedupe(p.Write)
	if p.Terminals {
		p.DenyTerminals = existingTerminals()
	}
	return p, nil
}

// existingTerminals lists the pseudo-terminal devices open now.
func existingTerminals() []string {
	entries, err := os.ReadDir("/dev")
	if err != nil {
		return nil
	}
	out := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "ttys") && len(name) > 4 && strings.Trim(name[4:], "0123456789") == "" {
			out = append(out, "/dev/"+name)
		}
	}
	return out
}

// inheritedTerminals are the terminal devices an exec's standard streams
// are: the terminal it was started in, which it already holds. A shell
// sets its process group on it, and a tmux server opens its client's by
// name.
func inheritedTerminals(streams ...any) []string {
	devices := map[uint64]bool{}
	for _, stream := range streams {
		file, ok := stream.(*os.File)
		if !ok || file == nil {
			continue
		}
		info, err := file.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			devices[uint64(st.Rdev)] = true
		}
	}
	if len(devices) == 0 {
		return nil
	}
	out := []string{}
	for _, path := range existingTerminals() {
		var st syscall.Stat_t
		if syscall.Stat(path, &st) == nil && devices[uint64(st.Rdev)] {
			out = append(out, path)
		}
	}
	return out
}

// ancestors lists every directory above path, for metadata access: a
// process resolving a granted path must be able to look up its parents.
func ancestors(path string) []string {
	out := []string{}
	for dir := filepath.Dir(path); dir != "/" && dir != "."; dir = filepath.Dir(dir) {
		out = append(out, dir)
	}
	return out
}
