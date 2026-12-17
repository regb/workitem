package config

import (
	"slices"
	"strings"
	"testing"
)

func TestProjectKeepPaths(t *testing.T) {
	cfg, _, err := ReadProject(strings.NewReader("[workspace]\nkeep = [\"node_modules/\", \".direnv\", \"web/node_modules\", \"node_modules\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"node_modules", ".direnv", "web/node_modules"}; !slices.Equal(cfg.Workspace.Keep, want) {
		t.Fatalf("keep = %q, want %q", cfg.Workspace.Keep, want)
	}
	// Only the [workspace] table holds it.
	if cfg, _, err := ReadProject(strings.NewReader("keep = [\"node_modules\"]\n")); err != nil || len(cfg.Workspace.Keep) != 0 {
		t.Fatalf("a top-level keep was read: %q %v", cfg.Workspace.Keep, err)
	}
	for _, bad := range []string{"../outside", "/etc", "a/../../b", "a/./b", ".", "", ".git", "sub/.git/hooks", "*.log", "dist[0]", "!x", "#x", " x", "a\\b", "a\nb"} {
		if _, _, err := ReadProject(strings.NewReader("[workspace]\nkeep = [" + quote(bad) + "]\n")); err == nil || !strings.Contains(err.Error(), "workspace.keep") {
			t.Errorf("keep %q accepted: %v", bad, err)
		}
	}
	many := make([]string, MaxKeepPaths+1)
	for i := range many {
		many[i] = quote("p" + strings.Repeat("x", i))
	}
	if _, _, err := ReadProject(strings.NewReader("[workspace]\nkeep = [" + strings.Join(many, ",") + "]\n")); err == nil {
		t.Fatal("an unbounded keep list was accepted")
	}
}

func quote(s string) string {
	return "\"" + strings.NewReplacer("\\", "\\\\", "\n", "\\n", "\"", "\\\"").Replace(s) + "\""
}
