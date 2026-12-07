package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"sort"
)

// systemToolDirs hold the programs of the operating system and of package
// managers. A slot that runs the system's programs may read and run
// everything under those that exist.
var systemToolDirs = []string{
	"/bin", "/sbin", "/usr/bin", "/usr/sbin", "/usr/libexec", "/nix/store",
	"/Library/Developer/CommandLineTools", "/Applications/Xcode.app/Contents/Developer",
}

// packagePrefixes are package managers' prefixes: what is in them is
// granted as tool directories, except packagePrefixState.
var packagePrefixes = []string{"/usr/local", "/opt/homebrew", "/opt/local"}

// packagePrefixState are a prefix's directories of configuration and
// service data: Homebrew's postgres, redis or nginx keep theirs, which can
// hold credentials, in etc and var.
var packagePrefixState = map[string]bool{"etc": true, "var": true}

// maxHomeTools bounds the programs taken from one PATH directory inside
// the home directory.
const maxHomeTools = 256

// tools is what a slot that runs the system's programs may run beyond its
// named executables.
type tools struct {
	// Dirs may be read and run from, with what is under them.
	Dirs []Path
	// Links are the symbolic links the directories are named through.
	Links []string
	// PATH lists the daemon's PATH directories outside the home directory,
	// as named and in order: the slot's PATH after its bin.
	PATH []string
	// Home are the daemon's PATH directories inside the home directory,
	// whose programs are granted one by one.
	Home []string
}

// findTools finds the program directories of the system, of package
// managers and of the daemon's PATH. A directory inside the home directory
// is never granted whole: it lists its programs, which may be granted each.
// Nothing protected is granted: wi's own directories, nor a top-level
// directory other than the system's own.
func (d Driver) findTools(searchPath string) tools {
	var t tools
	seen := map[string]bool{}
	add := func(named, resolved string) {
		if !seen[resolved] {
			seen[resolved] = true
			t.Dirs = append(t.Dirs, Path{Path: resolved, Dir: true})
		}
		if links, err := symlinkChain(named); err == nil {
			t.Links = append(t.Links, links...)
		}
	}
	for _, dir := range systemToolDirs {
		resolved, ok := toolDir(dir)
		if !ok || d.protectedTool(resolved) {
			continue
		}
		add(dir, resolved)
	}
	for _, prefix := range packagePrefixes {
		resolved, ok := toolDir(prefix)
		if !ok {
			continue
		}
		entries, err := os.ReadDir(resolved)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if packagePrefixState[entry.Name()] {
				continue
			}
			child, ok := toolDir(filepath.Join(resolved, entry.Name()))
			if !ok || d.protectedTool(child) || d.inPrefixState(child) {
				continue
			}
			add(filepath.Join(prefix, entry.Name()), child)
		}
	}
	homes := d.homeForms()
	for _, dir := range filepath.SplitList(searchPath) {
		if !filepath.IsAbs(dir) {
			continue
		}
		dir = filepath.Clean(dir)
		resolved, ok := toolDir(dir)
		if !ok {
			continue
		}
		inHome := false
		for _, home := range homes {
			if within(dir, home) || within(resolved, home) {
				inHome = true
			}
		}
		switch {
		case d.protectedRoot(dir) || d.protectedRoot(resolved) || d.inPrefixState(resolved):
			continue
		case inHome:
			t.Home = append(t.Home, dir)
		case resolved == "/" || filepath.Dir(resolved) == "/" && !seen[resolved]:
			// A top-level directory is granted only as a system one.
			continue
		default:
			add(dir, resolved)
			t.PATH = append(t.PATH, dir)
		}
	}
	t.Dirs = dedupe(t.Dirs)
	sort.Strings(t.Links)
	return t
}

// homeTools resolves the programs of the PATH directories inside the home
// directory, in PATH order: the first of a name wins, as on PATH. One that
// cannot be resolved, or resolves into a protected path, is left out.
func (d Driver) homeTools(ctx context.Context, resolver Resolver, dirs []string) []Executable {
	out := []Executable{}
	seen := map[string]bool{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		taken := 0
		for _, entry := range entries {
			if taken >= maxHomeTools {
				break
			}
			name := entry.Name()
			if seen[name] || name == "" || name[0] == '.' {
				continue
			}
			path := filepath.Join(dir, name)
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil || d.Protected.check(resolved) != nil || d.protectedRoot(resolved) {
				continue
			}
			info, err := os.Stat(resolved)
			if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
				continue
			}
			executable, err := resolver.Resolve(ctx, path)
			if err != nil {
				continue
			}
			seen[name] = true
			taken++
			out = append(out, executable)
		}
	}
	return out
}

// inPrefixState reports path inside, or holding, a package prefix's
// configuration and service data.
func (d Driver) inPrefixState(path string) bool {
	for _, prefix := range packagePrefixes {
		resolved, ok := toolDir(prefix)
		if !ok {
			continue
		}
		for name := range packagePrefixState {
			state := filepath.Join(resolved, name)
			if within(path, state) || within(state, path) {
				return true
			}
		}
	}
	return false
}

// toolDir resolves dir, reporting whether it is an existing directory.
func toolDir(dir string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(resolved)
	return resolved, err == nil && info.IsDir()
}

// protectedTool reports a tool directory that would grant wi's own
// directories or the home directory.
func (d Driver) protectedTool(dir string) bool {
	if d.protectedRoot(dir) {
		return true
	}
	for _, home := range d.homeForms() {
		if within(dir, home) || within(home, dir) {
			return true
		}
	}
	return false
}

// protectedRoot reports path in or above one of wi's own directories.
func (d Driver) protectedRoot(path string) bool {
	for _, root := range d.Protected.Roots {
		for _, protected := range resolvedForms(root) {
			if within(path, protected) || within(protected, path) {
				return true
			}
		}
	}
	return false
}

// homeForms is the home directory as named and resolved.
func (d Driver) homeForms() []string {
	home := d.Protected.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" || !filepath.IsAbs(home) {
		return nil
	}
	return resolvedForms(home)
}
