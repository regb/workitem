package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SlotIsolationVariable tells a driver the isolation of the slot it runs
// in. In an enclosing slot, Claude's configuration directory is the slot's
// own, not the user's.
const SlotIsolationVariable = "WI_SLOT_ISOLATION"

// SlotTransportVariable is "relayed" in a slot whose files the host does not
// share: a container, a VM, or a remote machine, whose isolation may be none.
const SlotTransportVariable = "WI_SLOT_TRANSPORT"

// relayedSlot reports a driver running in such a slot.
func relayedSlot(value string) bool { return value == "relayed" }

// AccountConfigVariable tells the driver that CLAUDE_CONFIG_DIR is the
// configuration directory of the item's account, which wi prepares: one wi
// keeps for a token, or one the user gave the account. It is
// agentdriver.ManagedConfigVariable.
const AccountConfigVariable = "WI_ACCOUNT_CONFIG"

// enclosedSetup prepares Claude in an enclosing slot, whose configuration
// directory is private to the slot and starts empty: onboarding is marked
// done, the working directory trusted when wi says it may be, and Claude's
// temporary files kept in the slot. An account's configuration directory
// on the host is prepared the same way, and so is that of the account wi
// uses on a remote machine: every checkout there has a path of its own, which
// nobody could trust beforehand. The user's own configuration on wi's host is
// never written.
func enclosedSetup(env []string, cwd string, trusted bool) ([]string, error) {
	values := map[string]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	isolation := values[SlotIsolationVariable]
	enclosed := isolation != "" && isolation != "none"
	account := values[AccountConfigVariable] == "1"
	if account {
		// Only the driver reads it.
		kept := env[:0:0]
		for _, entry := range env {
			if !strings.HasPrefix(entry, AccountConfigVariable+"=") {
				kept = append(kept, entry)
			}
		}
		env = kept
	}
	if !enclosed && !account && !relayedSlot(values[SlotTransportVariable]) {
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
	if enclosed && values["CLAUDE_CODE_TMPDIR"] == "" && filepath.IsAbs(values["TMPDIR"]) {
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
		for _, key := range trustKeys(cwd) {
			project, _ := projects[key].(map[string]any)
			if project == nil {
				project = map[string]any{}
			}
			project["hasTrustDialogAccepted"] = true
			projects[key] = project
		}
		config["projects"] = projects
	})
}

// trustKeys are the paths Claude may look up the working directory's trust
// under: the directory as given and resolved, and, for a Git worktree, the
// repository it belongs to, since Claude trusts a worktree through its
// repository's common Git directory.
func trustKeys(cwd string) []string {
	keys := []string{cwd}
	add := func(path string) {
		for _, key := range keys {
			if key == path {
				return
			}
		}
		keys = append(keys, path)
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		add(resolved)
	}
	if common := worktreeCommonDir(cwd); common != "" {
		add(common)
		if resolved, err := filepath.EvalSymlinks(common); err == nil {
			add(resolved)
		}
	}
	return keys
}

// worktreeCommonDir reads the common Git directory of a linked worktree at
// dir from its .git file, or returns "" when dir is not one.
func worktreeCommonDir(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil || len(data) > 4096 {
		return ""
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok || gitDir == "" {
		return ""
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	data, err = os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil || len(data) > 4096 {
		return ""
	}
	common := strings.TrimSpace(string(data))
	if common == "" {
		return ""
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	return filepath.Clean(common)
}

const (
	// staleLock is the age from which Claude takes a lock for one left by a
	// process that died: it renews its own meanwhile.
	staleLock = 10 * time.Second
	// lockWait bounds waiting for a lock.
	lockWait = 15 * time.Second
)

// lockJSON takes the lock Claude itself takes to change path, the directory
// path.lock: agents that share an account's configuration change it at the
// same time. A lock that does not come free in time is not waited for: the
// agent has to start, and the file is replaced whole all the same.
func lockJSON(path string) (unlock func()) {
	lock := path + ".lock"
	for deadline := time.Now().Add(lockWait); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		err := os.Mkdir(lock, 0o700)
		if err == nil {
			return func() { _ = os.Remove(lock) }
		}
		if !os.IsExist(err) {
			break
		}
		if info, err := os.Stat(lock); err == nil && time.Since(info.ModTime()) > staleLock {
			_ = os.Remove(lock)
		}
	}
	return func() {}
}

// updateJSON changes a JSON object file in place, creating it when missing
// and keeping what it does not change. The file is replaced atomically, and
// left alone when it holds the change already.
func updateJSON(path string, change func(map[string]any)) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	defer lockJSON(path)()
	config := map[string]any{}
	var before []byte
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
			if before, err = json.MarshalIndent(config, "", "  "); err != nil {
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
	if before != nil && bytes.Equal(before, data) {
		return nil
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
