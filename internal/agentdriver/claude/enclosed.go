package claude

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// SlotIsolationVariable tells a driver the isolation of the slot it runs
// in. In an enclosing slot, Claude's configuration directory is the slot's
// own, not the user's.
const SlotIsolationVariable = "WI_SLOT_ISOLATION"

// enclosedSetup prepares Claude in an enclosing slot, whose configuration
// directory is private to the slot and starts empty: onboarding is marked
// done, the working directory trusted when wi says it may be, and Claude's
// temporary files kept in the slot. On the host, the user's own
// configuration is never written.
func enclosedSetup(env []string, cwd string, trusted bool) ([]string, error) {
	values := map[string]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	isolation := values[SlotIsolationVariable]
	if isolation == "" || isolation == "none" {
		return env, nil
	}
	root := values["CLAUDE_CONFIG_DIR"]
	if !filepath.IsAbs(root) {
		return env, fmt.Errorf("Claude configuration directory must be absolute")
	}
	if err := seedConfig(filepath.Join(root, ".claude.json"), cwd, trusted); err != nil {
		return env, fmt.Errorf("prepare Claude configuration in the slot: %w", err)
	}
	// wi runs Claude with --dangerously-skip-permissions; on the host the
	// user accepted that once, in a slot nobody can answer the prompt.
	if err := updateJSON(filepath.Join(root, "settings.json"), func(settings map[string]any) {
		settings["skipDangerousModePermissionPrompt"] = true
	}); err != nil {
		return env, fmt.Errorf("prepare Claude settings in the slot: %w", err)
	}
	// Claude keeps temporary files in /tmp/claude-UID unless told; a slot
	// reaches only its own temporary directory.
	if values["CLAUDE_CODE_TMPDIR"] == "" && filepath.IsAbs(values["TMPDIR"]) {
		env = append(env, "CLAUDE_CODE_TMPDIR="+values["TMPDIR"])
	}
	return env, nil
}

// seedConfig marks onboarding done and, when trusted, the project trusted in
// Claude's global configuration file, keeping everything else in it.
func seedConfig(path, cwd string, trusted bool) error {
	return updateJSON(path, func(config map[string]any) {
		config["hasCompletedOnboarding"] = true
		if !trusted {
			return
		}
		projects, _ := config["projects"].(map[string]any)
		if projects == nil {
			projects = map[string]any{}
		}
		project, _ := projects[cwd].(map[string]any)
		if project == nil {
			project = map[string]any{}
		}
		project["hasTrustDialogAccepted"] = true
		projects[cwd] = project
		config["projects"] = projects
	})
}

// updateJSON changes a JSON object file in place, creating it when missing
// and keeping what it does not change. The file is replaced atomically.
func updateJSON(path string, change func(map[string]any)) error {
	config := map[string]any{}
	file, err := os.Open(path)
	if err == nil {
		data, readErr := io.ReadAll(io.LimitReader(file, 64<<20))
		file.Close()
		if readErr != nil {
			return readErr
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &config); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	change(config)
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".wi-")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}
