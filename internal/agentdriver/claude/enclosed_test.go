package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// On the host Claude's configuration is the user's and is left alone; in
// an enclosing slot the private configuration is seeded, keeping what it
// had, and Claude's temporary files go to the slot's.
func TestEnclosedSetupSeedsOnlyTheSlotsConfiguration(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, ".claude.json")
	host := []string{"CLAUDE_CONFIG_DIR=" + root, "TMPDIR=/slot/tmp"}
	for _, isolation := range []string{"", "none"} {
		env := host
		if isolation != "" {
			env = append(env, SlotIsolationVariable+"="+isolation)
		}
		got, err := enclosedSetup(env, "/slot/checkout", true)
		if err != nil || len(got) != len(env) {
			t.Fatalf("isolation %q: %v %v", isolation, got, err)
		}
		for _, name := range []string{config, filepath.Join(root, "settings.json")} {
			if _, err := os.Stat(name); !os.IsNotExist(err) {
				t.Fatalf("isolation %q wrote %s", isolation, name)
			}
		}
	}
	if err := os.WriteFile(config, []byte(`{"userID":"kept","projects":{"/other":{"allowedTools":["x"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(host, SlotIsolationVariable+"=process")
	got, err := enclosedSetup(env, "/slot/checkout", true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "CLAUDE_CODE_TMPDIR=/slot/tmp") {
		t.Fatal(got)
	}
	var seeded struct {
		UserID     string                    `json:"userID"`
		Onboarding bool                      `json:"hasCompletedOnboarding"`
		Projects   map[string]map[string]any `json:"projects"`
	}
	data, err := os.ReadFile(config)
	if err != nil || json.Unmarshal(data, &seeded) != nil {
		t.Fatalf("%s %v", data, err)
	}
	if seeded.UserID != "kept" || !seeded.Onboarding || seeded.Projects["/slot/checkout"]["hasTrustDialogAccepted"] != true || seeded.Projects["/other"] == nil {
		t.Fatalf("%s", data)
	}
	settings, err := os.ReadFile(filepath.Join(root, "settings.json"))
	if err != nil || !strings.Contains(string(settings), `"skipDangerousModePermissionPrompt": true`) {
		t.Fatalf("settings: %s %v", settings, err)
	}
	// Not trusted: onboarding only.
	other := t.TempDir()
	if _, err := enclosedSetup([]string{"CLAUDE_CONFIG_DIR=" + other, SlotIsolationVariable + "=process", "CLAUDE_CODE_TMPDIR=/set"}, "/slot/checkout", false); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(other, ".claude.json"))
	if string(data) == "" || json.Valid(data) == false || containsTrust(data) {
		t.Fatalf("%s", data)
	}
	if _, err := enclosedSetup([]string{"CLAUDE_CONFIG_DIR=relative", SlotIsolationVariable + "=process"}, "/c", true); err == nil {
		t.Fatal("relative configuration directory accepted")
	}
}

// A remote machine isolates nothing, but its checkouts are wi's and nobody
// could trust them beforehand: its configuration is seeded too, keeping what
// the account had. Claude's temporary files stay the machine's.
func TestRemoteConfigurationIsSeeded(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"model":"kept"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{"CLAUDE_CONFIG_DIR=" + root, "TMPDIR=/slot/tmp", SlotIsolationVariable + "=none", SlotTransportVariable + "=relayed"}
	got, err := enclosedSetup(env, "/slot/checkout", true)
	if err != nil || !slices.Equal(got, env) {
		t.Fatalf("%v %v", got, err)
	}
	data, err := os.ReadFile(filepath.Join(root, ".claude.json"))
	if err != nil || !strings.Contains(string(data), `"hasCompletedOnboarding": true`) || !containsTrust(data) {
		t.Fatalf("configuration: %s %v", data, err)
	}
	settings, err := os.ReadFile(filepath.Join(root, "settings.json"))
	if err != nil || !strings.Contains(string(settings), `"skipDangerousModePermissionPrompt": true`) || !strings.Contains(string(settings), `"model": "kept"`) {
		t.Fatalf("settings: %s %v", settings, err)
	}
}

func containsTrust(data []byte) bool {
	var config map[string]any
	_ = json.Unmarshal(data, &config)
	_, ok := config["projects"]
	return ok
}

// An account's configuration directory on the host is seeded as a slot's
// is, the variable that says so goes no further than the driver, and
// Claude's temporary files stay where the host keeps them.
func TestAccountConfigurationIsSeededOnTheHost(t *testing.T) {
	root := t.TempDir()
	env := []string{"CLAUDE_CONFIG_DIR=" + root, "TMPDIR=/host/tmp", AccountConfigVariable + "=1"}
	got, err := enclosedSetup(env, "/work/checkout", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range got {
		if strings.HasPrefix(entry, AccountConfigVariable+"=") || strings.HasPrefix(entry, "CLAUDE_CODE_TMPDIR=") {
			t.Fatalf("environment: %v", got)
		}
	}
	data, err := os.ReadFile(filepath.Join(root, ".claude.json"))
	if err != nil || !strings.Contains(string(data), `"hasCompletedOnboarding": true`) || !strings.Contains(string(data), `"/work/checkout"`) {
		t.Fatalf("configuration: %s %v", data, err)
	}
	if settings, err := os.ReadFile(filepath.Join(root, "settings.json")); err != nil || !strings.Contains(string(settings), `"skipDangerousModePermissionPrompt": true`) {
		t.Fatalf("settings: %s %v", settings, err)
	}
}

// Claude trusts a worktree through its repository, so a host slot's account
// configuration trusts the repository's common Git directory as well.
func TestAccountConfigurationTrustsTheWorktreesRepository(t *testing.T) {
	base := t.TempDir()
	store := filepath.Join(base, "store.git")
	gitDir := filepath.Join(store, "worktrees", "slot-0001")
	slot := filepath.Join(base, "slot-0001")
	for _, dir := range []string{gitDir, slot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(slot, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if _, err := enclosedSetup([]string{"CLAUDE_CONFIG_DIR=" + root, AccountConfigVariable + "=1"}, slot, true); err != nil {
		t.Fatal(err)
	}
	var config struct {
		Projects map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	data, err := os.ReadFile(filepath.Join(root, ".claude.json"))
	if err != nil || json.Unmarshal(data, &config) != nil {
		t.Fatalf("configuration: %s %v", data, err)
	}
	resolved, _ := filepath.EvalSymlinks(store)
	for _, key := range []string{slot, store, resolved} {
		if !config.Projects[key].Trusted {
			t.Fatalf("%s not trusted: %s", key, data)
		}
	}
	// Without trust nothing is recorded.
	other := t.TempDir()
	if _, err := enclosedSetup([]string{"CLAUDE_CONFIG_DIR=" + other, AccountConfigVariable + "=1"}, slot, false); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(other, ".claude.json")); strings.Contains(string(data), "hasTrustDialogAccepted") {
		t.Fatalf("untrusted configuration: %s", data)
	}
}
