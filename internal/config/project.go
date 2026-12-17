package config

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/regb/workitem/internal/model"
)

const ProjectConfigRelativePath = ".config/wi.toml"

func LoadProjectForRepository(root string) (ProjectConfig, []string, error) {
	return LoadProject(filepath.Join(root, ProjectConfigRelativePath))
}
func LoadProject(path string) (ProjectConfig, []string, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return ProjectConfig{}, nil, nil
	}
	if err != nil {
		return ProjectConfig{}, nil, fmt.Errorf("open project config: %w", err)
	}
	defer f.Close()
	return ReadProject(f)
}

// Project files contain declarative defaults only. They cannot register code,
// grant execution trust, or override operator-owned plugin policy.
func ReadProject(reader io.Reader) (ProjectConfig, []string, error) {
	var cfg ProjectConfig
	data, err := io.ReadAll(io.LimitReader(reader, 1<<20+1))
	if err != nil {
		return cfg, nil, err
	}
	if len(data) > 1<<20 {
		return cfg, nil, fmt.Errorf("project config exceeds 1 MiB")
	}
	root := map[string]any{}
	if err := toml.Unmarshal(data, &root); err != nil {
		return cfg, nil, fmt.Errorf("parse project config: %w", err)
	}
	for _, key := range []string{"plugins", "extensions", "repositories"} {
		if _, ok := root[key]; ok {
			return cfg, nil, fmt.Errorf("project configuration cannot set operator-owned %s", key)
		}
	}
	// Other sections remain ignored; only the safe subset is decoded.
	safe := map[string]any{"item": root["item"], "workspace": root["workspace"]}
	b, err := json.Marshal(safe)
	if err != nil {
		return cfg, nil, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, nil, err
	}
	if _, err := model.NormalizeLabels(cfg.Item.Defaults.Labels); err != nil {
		return cfg, nil, fmt.Errorf("project item.defaults.labels: %w", err)
	}
	if command := cfg.Workspace.Setup.Run; len(command) > 4096 || strings.ContainsRune(command, 0) {
		return cfg, nil, fmt.Errorf("project workspace.setup.run must be text of at most 4096 bytes")
	}
	keep, err := NormalizeKeep(cfg.Workspace.Keep)
	if err != nil {
		return cfg, nil, fmt.Errorf("project workspace.keep: %w", err)
	}
	cfg.Workspace.Keep = keep
	return cfg, nil, nil
}

// MaxKeepPaths bounds a repository's keep list.
const MaxKeepPaths = 64

// NormalizeKeep checks a keep list: plain relative paths inside the
// checkout, without wildcards, outside its Git directory. A trailing slash
// is dropped. Duplicates are removed; the order is kept.
func NormalizeKeep(paths []string) ([]string, error) {
	if len(paths) > MaxKeepPaths {
		return nil, fmt.Errorf("at most %d paths", MaxKeepPaths)
	}
	out := []string{}
	seen := map[string]bool{}
	for _, raw := range paths {
		p := strings.TrimSuffix(raw, "/")
		if err := validKeepPath(p); err != nil {
			return nil, fmt.Errorf("%q: %w", raw, err)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

func validKeepPath(p string) error {
	switch {
	case p == "" || len(p) > 1024:
		return fmt.Errorf("must be a path of 1 to 1024 bytes")
	case strings.HasPrefix(p, "/"):
		return fmt.Errorf("must be relative to the checkout")
	case path.Clean(p) != p || p == "." || !filepath.IsLocal(p):
		return fmt.Errorf("must be a clean path inside the checkout")
	case strings.ContainsAny(p, "*?[]\\!#\x00\n\r\t"):
		return fmt.Errorf("must name a path, without wildcards, escapes or control characters")
	case strings.TrimSpace(p) != p:
		return fmt.Errorf("must not start or end with a space")
	}
	for _, part := range strings.Split(p, "/") {
		if strings.EqualFold(part, ".git") {
			return fmt.Errorf("must not name Git's own directory")
		}
	}
	return nil
}
