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

func containsTrust(data []byte) bool {
	var config map[string]any
	_ = json.Unmarshal(data, &config)
	_, ok := config["projects"]
	return ok
}
