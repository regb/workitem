package privateprocess

import (
	"path/filepath"
	"strings"
)

// Environment keeps tooling available but removes live Wi, Pi, tmux,
// and direnv context. All filesystem namespaces belong to the supplied root.
func Environment(base []string, root string) []string {
	env := make([]string, 0, len(base)+8)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if key == "HOME" || strings.HasPrefix(key, "XDG_") || strings.HasPrefix(key, "WI_") || strings.HasPrefix(key, "PI_") || strings.HasPrefix(key, "DIRENV_") || strings.HasPrefix(key, "GIT_") || key == "GOBIN" || key == "GOPATH" || key == "TMUX" || key == "TMUX_PANE" || key == "TMUX_TMPDIR" {
			continue
		}
		env = append(env, entry)
	}
	for _, pair := range [][2]string{
		{"HOME", "home"}, {"XDG_DATA_HOME", "data"}, {"XDG_CONFIG_HOME", "config"},
		{"XDG_CACHE_HOME", "cache"}, {"XDG_STATE_HOME", "state"}, {"XDG_RUNTIME_DIR", "run"},
		{"PI_CODING_AGENT_DIR", "pi"}, {"GOBIN", "bin"}, {"GOPATH", "go"}, {"TMUX_TMPDIR", "tmux"},
	} {
		env = append(env, pair[0]+"="+filepath.Join(root, pair[1]))
	}
	// A private daemon does not read model prices from the network, nor
	// flush its database to disk on each commit: its data is throwaway.
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "WI_MODEL_PRICES_URL=off", "WI_DATABASE_SYNC=off")
}
