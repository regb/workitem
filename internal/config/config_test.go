package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/config"
	"github.com/regb/workitem/internal/plugins/bundled"
)

func TestAMissingConfigurationFileIsTheDefaults(t *testing.T) {
	cfg, warnings, err := config.Load(filepath.Join(t.TempDir(), "missing.toml"))
	if err != nil || len(warnings) != 0 {
		t.Fatalf("err=%v warnings=%+v", err, warnings)
	}
	if cfg.DeepWork.MaxActive != 2 || cfg.List.RepositoryFolders != 2 || cfg.Attention.Priority != "recent-request" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestLoadDriverDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, "[drivers.pi.defaults]\nexecutable = \"/opt/pi/bin/pi\"\nextensions = [\"/opt/pi/web-search.ts\"]\n")
	cfg, warnings, err := config.Load(path)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("err=%v warnings=%v", err, warnings)
	}
	if cfg.Drivers["pi"].Defaults["executable"] != "/opt/pi/bin/pi" {
		t.Fatalf("drivers=%+v", cfg.Drivers)
	}
	if extensions, ok := cfg.Drivers["pi"].Defaults["extensions"].([]string); !ok || len(extensions) != 1 {
		t.Fatalf("extensions=%#v", cfg.Drivers["pi"].Defaults["extensions"])
	}
}

func TestLoadDeepWorkListAndAgentStatusConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, "[deep_work]\nmax_active = 3\n\n[item.defaults]\nlabels = [\"personal\", \"Go Work\"]\n\n[list]\nrepository_folders = 3\nlabels = [\"+networking\", \"-personal\",]\n\n[attention]\npriority = \"recent-request\"\n\n[agent_status.markers]\nbusy = \"🤖\"\nidle = \"💬\"\nproblem = \"⚠️\"\n")
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DeepWork.MaxActive != 3 || len(cfg.Item.Defaults.Labels) != 2 || cfg.Item.Defaults.Labels[1] != "Go Work" || cfg.List.RepositoryFolders != 3 || len(cfg.List.Labels) != 2 || cfg.List.Labels[0] != "+networking" || cfg.List.Labels[1] != "-personal" || cfg.Attention.Priority != "recent-request" || cfg.AgentStatus.Markers.Busy != "🤖" || cfg.AgentStatus.Markers.Idle != "💬" || cfg.AgentStatus.Markers.Problem != "⚠️" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestLoadProjectItemDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wi.toml")
	writeFile(t, path, "[item.defaults]\nlabels = [\"backend\", \"team-one\"]\n\n[hooks.post-start]\nserver = \"ignored\"\n")
	cfg, warnings, err := config.LoadProject(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 || len(cfg.Item.Defaults.Labels) != 2 || cfg.Item.Defaults.Labels[0] != "backend" {
		t.Fatalf("cfg=%+v warnings=%+v", cfg, warnings)
	}
}

func TestLoadRejectsInvalidConfiguration(t *testing.T) {
	load := func(path string) error { _, _, err := config.Load(path); return err }
	withPlugins := func(path string) error { _, _, err := config.LoadWithRegistry(path, bundled.Registry()); return err }
	project := func(path string) error { _, _, err := config.LoadProject(path); return err }
	for _, tc := range []struct {
		name    string
		load    func(string) error
		content string
		want    string
	}{
		{"agent default in configuration", load, "default_agent = \"pi\"\n", "wi agent profile add"},
		{"agent profile in configuration", load, "[agents.pi]\ndriver = \"pi\"\n", "wi agent profile add"},
		{"retired direnv allowlist", withPlugins, "[direnv]\nauto_trust_repositories = [\"/srv/repos/one\", \"/srv/repos/two\"]\n", "no longer supported"},
		{"retired relative direnv allowlist", withPlugins, "[direnv]\nauto_trust_repositories = [\"relative/repo\"]\n", ""},
		{"invalid project default label", project, "[item.defaults]\nlabels = [\"bad!label\"]\n", ""},
		{"list labels not an array", load, "[list]\nlabels = \"+backend\"\n", ""},
		{"unknown attention priority", load, "[attention]\npriority = \"missing\"\n", ""},
		{"negative limit", load, "[deep_work]\nmax_active = -1\n", ""},
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		writeFile(t, path, tc.content)
		if err := tc.load(path); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want error containing %q", tc.name, err, tc.want)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := osWriteFile(path, []byte(content)); err != nil {
		t.Fatal(err)
	}
}

var osWriteFile = func(path string, b []byte) error {
	return os.WriteFile(path, b, 0o600)
}

func TestPluginTablesHoldRegistrationAndRegisteredOptions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	base := ""
	if err := os.WriteFile(path, []byte(base+"[plugins.github]\nenabled = true\nignore_authors = [\"codecov\"]\n[plugins.jira]\nmanifest = \"jira/plugin.json\"\ncommand = [\"jira-sync\",\"--quiet\"]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.LoadWithRegistry(path, bundled.Registry())
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Plugins["github"].Enabled || cfg.Plugins["jira"].Manifest != "jira/plugin.json" || len(cfg.Plugins["jira"].Command) != 2 {
		t.Fatal(cfg.Plugins)
	}
	if authors, ok := cfg.PluginSettings["github"]["ignore_authors"].([]any); !ok || len(authors) != 1 || authors[0] != "codecov" || cfg.PluginOrigins()["plugins.github.ignore_authors"] != "user" {
		t.Fatalf("settings = %#v", cfg.PluginSettings["github"])
	}
	for _, bad := range []string{"[plugins.github]\ninterval = \"5s\"\n", "[plugins.github.config]\nvalue = 1\n", "[plugins.github]\nenabled = 5\n", "[plugins.GitHub]\nenabled = true\n", "[plugins.github]\ninterval_seconds = 5\n", "[extensions.github]\nignore_authors = []\n"} {
		if err := os.WriteFile(path, []byte(base+bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := config.LoadWithRegistry(path, bundled.Registry()); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

// Daemon commands read [daemon] even when the rest of the configuration is
// incomplete, and the full loader accepts it.
func TestDaemonManagedSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if daemon, err := config.LoadDaemon(path); err != nil || daemon.Managed {
		t.Fatalf("missing file: %+v %v", daemon, err)
	}
	if err := os.WriteFile(path, []byte("[daemon]\nmanaged = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if daemon, err := config.LoadDaemon(path); err != nil || !daemon.Managed {
		t.Fatalf("incomplete file: %+v %v", daemon, err)
	}
	if err := os.WriteFile(path, []byte("[daemon]\nmanaged = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings, err := config.Load(path)
	if err != nil || !cfg.Daemon.Managed || len(warnings) != 0 {
		t.Fatalf("full load: %+v %v %v", cfg.Daemon, warnings, err)
	}
}

func TestReceiptRetention(t *testing.T) {
	for text, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "36h": 36 * time.Hour, "1h": time.Hour, "forever": 0} {
		if got, err := config.ParseReceiptRetention(text); err != nil || got != want {
			t.Errorf("%s: %v %v", text, got, err)
		}
	}
	for _, text := range []string{"", "7", "59m", "0d", "-1d", "0", "1.5d", "999999999d", "never"} {
		if got, err := config.ParseReceiptRetention(text); err == nil {
			t.Errorf("%q accepted as %v", text, got)
		}
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	load := func(content string) (config.Config, error) {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, warnings, err := config.Load(path)
		if len(warnings) != 0 {
			t.Fatalf("warnings: %v", warnings)
		}
		return cfg, err
	}
	if cfg, err := load(""); err != nil || cfg.Database.ReceiptRetention != "7d" {
		t.Fatalf("default: %+v %v", cfg.Database, err)
	}
	if _, err := load("[database]\nreceipt_retention = \"5m\"\n"); err == nil || !strings.Contains(err.Error(), "database.receipt_retention") {
		t.Fatalf("too short: %v", err)
	}
	cfg, err := load("[database]\nreceipt_retention = \"30d\"\n")
	if err != nil || cfg.Database.ReceiptRetention != "30d" {
		t.Fatalf("configured: %+v %v", cfg.Database, err)
	}
	if err := cfg.ApplyDaemonEnvironment(map[string]string{config.ReceiptRetentionVariable: ""}); err != nil || cfg.Database.ReceiptRetention != "30d" {
		t.Fatalf("empty override: %+v %v", cfg.Database, err)
	}
	if err := cfg.ApplyDaemonEnvironment(map[string]string{config.ReceiptRetentionVariable: "forever"}); err != nil || cfg.Database.ReceiptRetention != "forever" {
		t.Fatalf("override: %+v %v", cfg.Database, err)
	}
	if err := cfg.ApplyDaemonEnvironment(map[string]string{config.ReceiptRetentionVariable: "soon"}); err == nil || !strings.Contains(err.Error(), config.ReceiptRetentionVariable) {
		t.Fatalf("bad override: %v", err)
	}
}
