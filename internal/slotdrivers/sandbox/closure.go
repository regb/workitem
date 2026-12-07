package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"debug/elf"
	"debug/macho"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Executable is one executable a slot may run: the name it has on the
// slot's PATH, its resolved path, and the host paths it needs to load
// (its Nix closure, its non-system libraries, its script interpreter).
type Executable struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Requires []Path `json:"requires,omitempty"`
	// Links are the symbolic links the executable was named through, such
	// as ~/.local/bin/claude or a Nix profile's bin: a process in the slot
	// that runs it by that name must be able to follow them.
	Links []string `json:"links,omitempty"`
}

// Path is a host path in a policy. Dir grants the directory and what is
// under it; otherwise exactly the file.
type Path struct {
	Path string `json:"path"`
	Dir  bool   `json:"dir,omitempty"`
}

// systemPrefixes are readable by every sandbox (the operating system's
// libraries and data); executables under them need no closure.
var systemPrefixes = []string{"/System/", "/usr/lib/", "/usr/libexec/", "/usr/bin/", "/usr/sbin/", "/bin/", "/sbin/", "/lib/", "/lib64/", "/usr/lib64/", "/usr/share/"}

func isSystem(path string) bool {
	for _, prefix := range systemPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// Resolver finds executables and what they load.
type Resolver struct {
	// PATH searched for names.
	PATH string
	// NixStore runs nix-store; empty looks it up on PATH and in the
	// default profile.
	NixStore string
	// Covered are directories a slot may already read and run from: an
	// executable in one needs no closure of its own.
	Covered []Path
}

// covered reports path inside one of r.Covered.
func (r Resolver) covered(path string) bool {
	for _, dir := range r.Covered {
		if dir.Dir && within(path, dir.Path) {
			return true
		}
	}
	return false
}

// Resolve finds name (a name on PATH or an absolute path) and its closure.
// A name not found returns an error wrapping exec.ErrNotFound.
func (r Resolver) Resolve(ctx context.Context, name string) (Executable, error) {
	found := name
	if !filepath.IsAbs(name) {
		found = ""
		for _, dir := range filepath.SplitList(r.PATH) {
			if !filepath.IsAbs(dir) {
				continue
			}
			candidate := filepath.Join(dir, name)
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
				found = candidate
				break
			}
		}
		if found == "" {
			return Executable{}, fmt.Errorf("%s: %w", name, exec.ErrNotFound)
		}
	}
	resolved, err := filepath.EvalSymlinks(found)
	if err != nil {
		return Executable{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return Executable{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return Executable{}, fmt.Errorf("%s is not an executable file", resolved)
	}
	var requires []Path
	if !r.covered(resolved) {
		if requires, err = r.closure(ctx, resolved, 0); err != nil {
			return Executable{}, err
		}
	}
	links, err := symlinkChain(found)
	if err != nil {
		return Executable{}, err
	}
	return Executable{Name: filepath.Base(name), Path: resolved, Requires: requires, Links: links}, nil
}

// symlinkChain lists the symbolic links met while resolving an absolute
// path, in order, whether they are its last element or a directory on the
// way. The links at the root into /private, which every policy allows, are
// left out.
func symlinkChain(path string) ([]string, error) {
	var links []string
	pending := strings.Split(strings.TrimPrefix(filepath.Clean(path), "/"), "/")
	current := "/"
	for hops := 0; len(pending) > 0; {
		part := pending[0]
		pending = pending[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			current = filepath.Dir(current)
			continue
		}
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			current = next
			continue
		}
		if hops++; hops > 40 {
			return nil, fmt.Errorf("%s: too many symbolic links", path)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return nil, err
		}
		if !rootLinks[next] {
			links = append(links, next)
		}
		if filepath.IsAbs(target) {
			current = "/"
		}
		pending = append(strings.Split(strings.TrimPrefix(target, "/"), "/"), pending...)
	}
	return links, nil
}

// rootLinks are the root's links into /private on macOS.
var rootLinks = map[string]bool{"/tmp": true, "/var": true, "/etc": true}

func (r Resolver) closure(ctx context.Context, path string, depth int) ([]Path, error) {
	if depth > 4 {
		return nil, fmt.Errorf("executable %s: interpreter chain too deep", path)
	}
	if root := nixStorePath(path); root != "" {
		return r.nixClosure(ctx, root), nil
	}
	if isSystem(path) {
		return nil, nil
	}
	requires := []Path{}
	for _, library := range libraries(path) {
		resolved, err := filepath.EvalSymlinks(library)
		if err != nil || isSystem(resolved) {
			continue
		}
		if root := nixStorePath(resolved); root != "" {
			requires = append(requires, r.nixClosure(ctx, root)...)
			continue
		}
		requires = append(requires, Path{Path: resolved})
	}
	if interpreter := shebang(path); interpreter != "" {
		if filepath.Base(interpreter) == "env" {
			return requires, nil
		}
		resolved, err := filepath.EvalSymlinks(interpreter)
		if err != nil {
			return nil, fmt.Errorf("executable %s: interpreter: %w", path, err)
		}
		requires = append(requires, Path{Path: resolved})
		more, err := r.closure(ctx, resolved, depth+1)
		if err != nil {
			return nil, err
		}
		requires = append(requires, more...)
	}
	return requires, nil
}

// nixStorePath returns /nix/store/HASH-NAME for a path inside the store.
func nixStorePath(path string) string {
	rest, ok := strings.CutPrefix(path, "/nix/store/")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	if name == "" || name == "." || name == ".." {
		return ""
	}
	return "/nix/store/" + name
}

// nixClosure lists the store paths a store path refers to, itself included.
// Without nix-store, only the store path itself is granted.
func (r Resolver) nixClosure(ctx context.Context, root string) []Path {
	tool := r.NixStore
	if tool == "" {
		for _, dir := range append(filepath.SplitList(r.PATH), "/nix/var/nix/profiles/default/bin", "/run/current-system/sw/bin") {
			candidate := filepath.Join(dir, "nix-store")
			if filepath.IsAbs(candidate) {
				if _, err := os.Stat(candidate); err == nil {
					tool = candidate
					break
				}
			}
		}
	}
	paths := []Path{{Path: root, Dir: true}}
	if tool == "" {
		return paths
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, tool, "--query", "--requisites", root).Output()
	if err != nil {
		return paths
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != root && nixStorePath(line) == line {
			paths = append(paths, Path{Path: line, Dir: true})
		}
	}
	return paths
}

// libraries lists the absolute library paths a binary loads.
func libraries(path string) []string {
	if file, err := macho.Open(path); err == nil {
		defer file.Close()
		libs, _ := file.ImportedLibraries()
		return absoluteOnly(libs)
	}
	if file, err := macho.OpenFat(path); err == nil {
		defer file.Close()
		seen := []string{}
		for _, arch := range file.Arches {
			libs, _ := arch.ImportedLibraries()
			seen = append(seen, absoluteOnly(libs)...)
		}
		return seen
	}
	if file, err := elf.Open(path); err == nil {
		defer file.Close()
		out := []string{}
		for _, prog := range file.Progs {
			if prog.Type == elf.PT_INTERP {
				data := make([]byte, prog.Filesz)
				if _, err := prog.ReadAt(data, 0); err == nil {
					out = append(out, strings.TrimRight(string(data), "\x00"))
				}
			}
		}
		libs, _ := file.ImportedLibraries()
		// ELF names libraries without paths; the loader finds them on its
		// search path, which a policy covers with the system directories.
		return append(out, absoluteOnly(libs)...)
	}
	return nil
}

func absoluteOnly(libs []string) []string {
	out := []string{}
	for _, lib := range libs {
		if filepath.IsAbs(lib) {
			out = append(out, lib)
		}
	}
	return out
}

// shebang returns a script's absolute interpreter, or "".
func shebang(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	line, err := bufio.NewReader(file).ReadString('\n')
	if err != nil && line == "" {
		return ""
	}
	rest, ok := strings.CutPrefix(line, "#!")
	if !ok {
		return ""
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 || !filepath.IsAbs(fields[0]) {
		return ""
	}
	return fields[0]
}

// dedupe sorts paths and drops those a granted directory already covers.
func dedupe(paths []Path) []Path {
	sort.Slice(paths, func(i, j int) bool {
		if paths[i].Path != paths[j].Path {
			return paths[i].Path < paths[j].Path
		}
		return paths[i].Dir && !paths[j].Dir
	})
	out := []Path{}
	for _, p := range paths {
		covered := false
		for _, kept := range out {
			if p.Path == kept.Path && (kept.Dir || !p.Dir) || kept.Dir && strings.HasPrefix(p.Path, kept.Path+"/") {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, p)
		}
	}
	return out
}
