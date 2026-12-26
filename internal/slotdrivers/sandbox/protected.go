package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Protected are host paths no profile setting may grant, whatever the
// operator meant: a setting that grants them undoes the sandbox.
type Protected struct {
	// Home is the user's home directory. Neither it, a directory above it,
	// nor a directory directly in it (~/.ssh, ~/.config, ~/Documents) may be
	// granted, nor anything under its secret directories. A login file
	// deeper in it may: that is what the home setting is for.
	Home string
	// Roots are wi's own directories (data, configuration, state, runtime):
	// nothing in them or above them may be granted.
	Roots []string
}

// homeSecrets are directories of the home directory nothing under which may
// be granted.
var homeSecrets = []string{".ssh", ".gnupg", ".aws", ".kube", ".docker", "Library/Keychains"}

// Check refuses a setting that grants a protected path in read, write,
// connect or home.
func (p Protected) Check(c Config) error {
	paths := append(append([]string(nil), c.Read...), c.Write...)
	paths = append(paths, c.Connect...)
	for _, name := range sortedKeys(c.Home) {
		paths = append(paths, c.Home[name])
	}
	for _, path := range paths {
		if err := p.check(path); err != nil {
			return err
		}
	}
	return nil
}

func (p Protected) check(path string) error {
	for _, candidate := range resolvedForms(path) {
		for _, root := range p.Roots {
			for _, protected := range resolvedForms(root) {
				if within(candidate, protected) || within(protected, candidate) {
					return fmt.Errorf("sandbox config: path %q would grant wi's own %s", path, root)
				}
			}
		}
		if p.Home == "" {
			continue
		}
		for _, home := range resolvedForms(p.Home) {
			if within(home, candidate) {
				return fmt.Errorf("sandbox config: path %q would grant the home directory", path)
			}
			rel, err := filepath.Rel(home, candidate)
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			for _, secret := range homeSecrets {
				if within(candidate, filepath.Join(home, secret)) {
					return fmt.Errorf("sandbox config: path %q is in the home directory's %s", path, secret)
				}
			}
			if !strings.Contains(rel, string(filepath.Separator)) {
				if info, err := os.Stat(candidate); err == nil && info.IsDir() {
					return fmt.Errorf("sandbox config: path %q is a whole directory of the home directory; name the files", path)
				}
			}
		}
	}
	return nil
}

// within reports path equal to dir or under it.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// resolvedForms is a path as named and with its links resolved, as far as
// it exists.
func resolvedForms(path string) []string {
	path = filepath.Clean(path)
	out := []string{path}
	resolved := path
	for dir, rest := path, ""; dir != "/" && dir != "."; dir, rest = filepath.Dir(dir), filepath.Join(filepath.Base(dir), rest) {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			resolved = filepath.Join(r, rest)
			break
		}
	}
	if resolved != path {
		out = append(out, resolved)
	}
	return out
}
