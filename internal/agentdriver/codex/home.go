package codex

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	toml "github.com/pelletier/go-toml/v2"
	protocol "github.com/regb/workitem/agentdriver/protocol"
)

// Environment variables the driver reads from its launch environment.
const (
	// homeVariable names the account's Codex home: the directory holding
	// its login (auth.json) and the user's config.toml. Codex's own
	// variable, so that `wi usage` reads the same login. The driver runs
	// Codex in an overlay home instead, and never passes it through.
	homeVariable = "CODEX_HOME"
	// apiKeyVariable carries an account's API key. Codex's app-server does
	// not read it; the driver logs the overlay home in with it.
	apiKeyVariable = "CODEX_API_KEY"
	// slotIsolationVariable tells the driver the isolation of its slot.
	slotIsolationVariable = "WI_SLOT_ISOLATION"
	// accountConfigVariable says CODEX_HOME is the account's, prepared by
	// wi; only the driver reads it.
	accountConfigVariable = "WI_ACCOUNT_CONFIG"
)

// overlay is a runtime's own CODEX_HOME. Codex keeps everything of a
// session in its home: the login, configuration, rollouts, sqlite indexes,
// memories and logs. The overlay shares only what must be shared:
//
//   - auth.json and auth.lock link to the account's home, so one login is
//     refreshed in one place under Codex's own lock;
//   - config.toml is the account's, copied, with wi's settings merged in,
//     so nothing Codex writes to it (as the TUI's folder trust) reaches the
//     user's file.
//
// Everything else is private to the runtime and removed with it, the
// rollout included: the conversation's locator holds it (see mirror.go).
type overlay struct {
	root string
	// Home is the overlay CODEX_HOME.
	Home string
	// Skills is where wi's skills are written, outside the home.
	Skills string
	// APIKey, when set, logs the overlay in, in place of a linked login.
	APIKey string
	// AccountHome is the home whose login the overlay links, if any.
	AccountHome string
}

func (o *overlay) remove() {
	if o != nil && o.root != "" {
		_ = os.RemoveAll(o.root)
	}
}

const (
	overlayPrefix = "wi-codex-"
	// ownerFile holds the process ID of the driver an overlay belongs to.
	ownerFile = "owner"
)

// sweepOverlays removes the overlays of drivers that ended without removing
// their own, killed with their runtime. Removing an overlay removes its
// links to the account's login, never what they point to.
func sweepOverlays(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), overlayPrefix) {
			continue
		}
		root := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(filepath.Join(root, ownerFile))
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 0 || pid == os.Getpid() {
			continue
		}
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			_ = os.RemoveAll(root)
		}
	}
}

// homeOptions is what an overlay is made of.
type homeOptions struct {
	// Environment is the launch environment: the host's with wi's over it.
	Environment map[string]string
	CWD         string
	Trusted     bool
	Skills      []protocol.Skill
	// TUI adds the settings Codex's TUI reads.
	TUI bool
}

// makeOverlay creates a runtime's Codex home in a private temporary
// directory, which an enclosing slot also reaches.
func makeOverlay(o homeOptions) (*overlay, error) {
	sweepOverlays(os.TempDir())
	root, err := os.MkdirTemp("", overlayPrefix)
	if err != nil {
		return nil, err
	}
	if root, err = filepath.Abs(root); err != nil {
		return nil, err
	}
	out := &overlay{root: root, Home: filepath.Join(root, "home"), Skills: filepath.Join(root, "skills")}
	fail := func(err error) (*overlay, error) {
		out.remove()
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(root, ownerFile), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		return fail(err)
	}
	if err := os.Mkdir(out.Home, 0o700); err != nil {
		return fail(err)
	}
	if err := os.Mkdir(filepath.Join(out.Home, "sessions"), 0o700); err != nil {
		return fail(err)
	}
	out.APIKey = strings.TrimSpace(o.Environment[apiKeyVariable])
	account := accountHome(o.Environment)
	config := map[string]any{}
	if account != "" {
		if info, err := os.Stat(account); err == nil && info.IsDir() {
			out.AccountHome = account
			if config, err = readConfig(filepath.Join(account, "config.toml")); err != nil {
				return fail(err)
			}
			if err := copyInstructions(account, out.Home); err != nil {
				return fail(err)
			}
			if out.APIKey == "" {
				for _, name := range []string{"auth.json", "auth.lock"} {
					if err := os.Symlink(filepath.Join(account, name), filepath.Join(out.Home, name)); err != nil {
						return fail(err)
					}
				}
			}
		}
	}
	settle(config, o)
	data, err := toml.Marshal(config)
	if err != nil {
		return fail(fmt.Errorf("write Codex configuration: %w", err))
	}
	if err := os.WriteFile(filepath.Join(out.Home, "config.toml"), data, 0o600); err != nil {
		return fail(err)
	}
	if err := writeSkills(out.Skills, o.Skills); err != nil {
		return fail(err)
	}
	return out, nil
}

// instructionFiles are the global instructions Codex reads from its home,
// the override first.
var instructionFiles = []string{"AGENTS.override.md", "AGENTS.md"}

// copyInstructions copies the account home's global instructions into the
// overlay, which Codex reads in place of the account's home. A copy, not a
// link, so that an enclosing slot, which reaches the overlay but not
// necessarily the account's home, reads them too.
func copyInstructions(account, home string) error {
	for _, name := range instructionFiles {
		data, err := os.ReadFile(filepath.Join(account, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read Codex instructions: %w", err)
		}
		if err := os.WriteFile(filepath.Join(home, name), data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// accountHome is the Codex home whose login and configuration the runtime
// uses: the account's, or the user's own where the driver runs (in an
// enclosing slot, the slot's).
func accountHome(env map[string]string) string {
	if home := env[homeVariable]; filepath.IsAbs(home) {
		return filepath.Clean(home)
	}
	if home := env["HOME"]; filepath.IsAbs(home) {
		return filepath.Join(home, ".codex")
	}
	return ""
}

// readConfig reads a Codex config.toml; a missing one is empty.
func readConfig(path string) (map[string]any, error) {
	config := map[string]any{}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return config, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 4<<20))
	if err != nil {
		return nil, err
	}
	if err := toml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("read Codex configuration %s: %w", path, err)
	}
	return config, nil
}

// settle merges wi's settings into a Codex configuration: no update check,
// the working directory trusted when wi says it may be, and, for the TUI,
// no first-run screens.
func settle(config map[string]any, o homeOptions) {
	config["check_for_update_on_startup"] = false
	if o.Trusted && o.CWD != "" {
		projects, _ := config["projects"].(map[string]any)
		if projects == nil {
			projects = map[string]any{}
		}
		keys := []string{o.CWD}
		if resolved, err := filepath.EvalSymlinks(o.CWD); err == nil && resolved != o.CWD {
			keys = append(keys, resolved)
		}
		for _, key := range keys {
			project, _ := projects[key].(map[string]any)
			if project == nil {
				project = map[string]any{}
			}
			project["trust_level"] = "trusted"
			projects[key] = project
		}
		config["projects"] = projects
	}
	if o.TUI {
		tui, _ := config["tui"].(map[string]any)
		if tui == nil {
			tui = map[string]any{}
		}
		tui["screen_reader_detection_done"] = true
		config["tui"] = tui
		notice, _ := config["notice"].(map[string]any)
		if notice == nil {
			notice = map[string]any{}
		}
		notice["hide_full_access_warning"] = true
		config["notice"] = notice
	}
}

// writeSkills writes wi's skills as Codex skill directories.
func writeSkills(root string, skills []protocol.Skill) error {
	if protocol.ValidateSkills(skills) != nil {
		skills = nil
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	for _, skill := range skills {
		dir := filepath.Join(root, skill.Name)
		for _, file := range skill.Files {
			path := filepath.Join(dir, filepath.FromSlash(file.Path))
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return err
			}
			mode := os.FileMode(0o600)
			if file.Executable {
				mode = 0o700
			}
			if err := os.WriteFile(path, file.Data, mode); err != nil {
				return err
			}
		}
	}
	return nil
}

// codexEnvironment is the environment Codex runs with: the launch
// environment without wi's account plumbing, the terminal multiplexer, or
// the account's API key, which reaches Codex only through its login, with
// CODEX_HOME the overlay.
func codexEnvironment(env map[string]string, home string) []string {
	out := make([]string, 0, len(env)+2)
	for key, value := range env {
		switch key {
		case "TMUX", "TMUX_PANE", "TMUX_TMPDIR", homeVariable, apiKeyVariable, accountConfigVariable:
			continue
		}
		out = append(out, key+"="+value)
	}
	if bundle := sandboxCertificates(env); bundle != "" {
		out = append(out, "SSL_CERT_FILE="+bundle)
	}
	return append(out, homeVariable+"="+home)
}

// systemCertificates is macOS's and most Linux systems' bundle.
var systemCertificates = []string{"/etc/ssl/cert.pem", "/etc/ssl/certs/ca-certificates.crt"}

// sandboxCertificates is the certificate bundle Codex needs in a process
// sandbox, which denies it the system's trust store: without one, every
// TLS connection fails. Elsewhere Codex keeps the system's trust, with
// what it adds (a company's certificate authority, say).
func sandboxCertificates(env map[string]string) string {
	if env[slotIsolationVariable] != "process" || env["SSL_CERT_FILE"] != "" {
		return ""
	}
	if bundle := env["NIX_SSL_CERT_FILE"]; bundle != "" {
		return bundle
	}
	for _, bundle := range systemCertificates {
		if info, err := os.Stat(bundle); err == nil && info.Mode().IsRegular() {
			return bundle
		}
	}
	return ""
}
