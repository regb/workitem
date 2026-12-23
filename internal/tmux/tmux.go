package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/regb/workitem/internal/model"
)

type SessionSpec struct {
	Name  string
	CWD   string
	Env   map[string]string
	Scrub []string
	// ShellCommand is the daemon-owned slot shell host prefix. It becomes the
	// session default-command so new windows and splits also enter the slot.
	ShellCommand []string
}

type LaunchSpec struct {
	SessionName      string
	WindowName       string
	CWD              string
	Command          []string
	Env              map[string]string
	Scrub            []string
	ReuseAgentWindow bool
}

type PaneInfo = model.TerminalPaneInfo

type Runner interface {
	Run(ctx context.Context, path string, args []string, env []string) ([]byte, error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, path string, args []string, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	if env != nil {
		cmd.Env = env
	}
	return cmd.CombinedOutput()
}

type Client struct {
	Path   string
	Runner Runner
}

func New(path string) Client {
	if path == "" {
		path = "tmux"
	}
	return Client{Path: path, Runner: ExecRunner{}}
}

func (c Client) HasSession(ctx context.Context, name string) (bool, error) {
	_, err := c.run(ctx, []string{"has-session", "-t", name}, nil)
	if err == nil {
		return true, nil
	}
	if isExitError(err) {
		return false, nil
	}
	return false, err
}

// EnsureSession creates a simple two-window tmux session when it does not already exist.
// It returns true when it created the session and false when an existing session was reused.
func (c Client) EnsureSession(ctx context.Context, spec SessionSpec) (bool, error) {
	if strings.TrimSpace(spec.Name) == "" {
		return false, fmt.Errorf("tmux session name is required")
	}
	if strings.TrimSpace(spec.CWD) == "" {
		return false, fmt.Errorf("tmux session working directory is required")
	}
	exists, err := c.HasSession(ctx, spec.Name)
	if err != nil {
		return false, err
	}
	if exists {
		if err := c.applySessionEnvironment(ctx, spec.Name, spec.Env, spec.Scrub); err != nil {
			return false, err
		}
		return false, c.configureSlotShell(ctx, spec.Name, spec.ShellCommand)
	}

	cmdEnv := mergeEnv(envWithoutKeys(os.Environ(), scrubSet(spec.Scrub)), spec.Env)
	// No option query before new-session: there may not be a server yet.
	// The shell host reads effective settings after tmux creates its pane.
	newSession := append([]string{"new-session", "-d", "-s", spec.Name, "-c", spec.CWD, "-n", "agent"}, spec.ShellCommand...)
	if _, err := c.run(ctx, newSession, cmdEnv); err != nil {
		return false, err
	}
	if err := c.applySessionEnvironment(ctx, spec.Name, spec.Env, spec.Scrub); err != nil {
		return true, err
	}
	if err := c.configureSlotShell(ctx, spec.Name, spec.ShellCommand); err != nil {
		return true, err
	}
	newWindow := []string{"new-window", "-t", spec.Name + ":", "-n", "shell", "-c", spec.CWD}
	if _, err := c.run(ctx, newWindow, windowEnv(spec.Env)); err != nil {
		return true, err
	}
	if _, err := c.run(ctx, []string{"select-window", "-t", spec.Name + ":agent"}, nil); err != nil {
		return true, err
	}
	return true, nil
}

// configureSlotShell retains the user's original default-command separately.
// The helper is also the session default, so tmux-created windows and splits
// enter the same slot. Re-ensuring never captures the wrapper as its own input.
func (c Client) configureSlotShell(ctx context.Context, session string, prefix []string) error {
	if len(prefix) == 0 {
		return nil
	}
	wrapper, err := ShellCommand(prefix)
	if err != nil {
		return err
	}
	wrapper = "exec " + wrapper
	marker, err := c.run(ctx, []string{"display-message", "-p", "-t", session, "#{@wi-slot-shell}"}, nil)
	if err != nil {
		return err
	}
	current, err := c.run(ctx, []string{"show-options", "-Av", "-t", session, "default-command"}, nil)
	if err != nil {
		return err
	}
	if previous := strings.TrimSuffix(string(marker), "\n"); previous == "" || previous != strings.TrimSuffix(string(current), "\n") {
		if _, err := c.run(ctx, []string{"set-option", "-t", session, "@wi-original-default-command", strings.TrimSuffix(string(current), "\n")}, nil); err != nil {
			return err
		}
	}
	if _, err := c.run(ctx, []string{"set-option", "-t", session, "@wi-slot-shell", wrapper}, nil); err != nil {
		return err
	}
	_, err = c.run(ctx, []string{"set-option", "-t", session, "default-command", wrapper}, nil)
	return err
}

// ShellSettings is queried inside a pane, including the first pane of a newly
// started tmux server. The conditional is evaluated atomically by tmux, so the
// helper never mistakes its wrapper for the user's original default-command.
func (c Client) ShellSettings(ctx context.Context, target string) (string, string, error) {
	shell, err := c.run(ctx, []string{"display-message", "-p", "-t", target, "#{default-shell}"}, nil)
	if err != nil {
		return "", "", err
	}
	command, err := c.run(ctx, []string{"display-message", "-p", "-t", target, "#{?@wi-slot-shell,#{@wi-original-default-command},#{default-command}}"}, nil)
	return strings.TrimSuffix(string(shell), "\n"), strings.TrimSuffix(string(command), "\n"), err
}

// applySessionEnvironment sets the requested environment on a session and marks
// scrubbed variables for removal from newly started processes.
func (c Client) applySessionEnvironment(ctx context.Context, name string, env map[string]string, scrub []string) error {
	for _, key := range scrub {
		if _, present := env[key]; present {
			continue
		}
		if _, err := c.run(ctx, []string{"set-environment", "-r", "-t", name, key}, nil); err != nil {
			return err
		}
	}
	return c.setSessionEnvironment(ctx, name, env)
}

func (c Client) setSessionEnvironment(ctx context.Context, name string, env map[string]string) error {
	for _, key := range sortedKeys(env) {
		if _, err := c.run(ctx, []string{"set-environment", "-t", name, key, env[key]}, nil); err != nil {
			return err
		}
	}
	return nil
}

// GlobalEnvironment returns the tmux server's global environment. This is the
// clean starting point for every session: it is what the user's own terminal
// sessions see, without direnv state that may be loaded in the pane that
// happens to launch wi.
func (c Client) GlobalEnvironment(ctx context.Context) (map[string]string, error) {
	return c.showEnvironment(ctx, "-g")
}

func (c Client) SessionEnvironment(ctx context.Context, name string) (map[string]string, error) {
	return c.showEnvironment(ctx, "-t", name)
}

func (c Client) showEnvironment(ctx context.Context, args ...string) (map[string]string, error) {
	tmuxArgs := append([]string{"show-environment"}, args...)
	out, err := c.run(ctx, tmuxArgs, nil)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "-") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			continue
		}
		env[key] = value
	}
	return env, nil
}

func (c Client) LaunchCommand(ctx context.Context, spec LaunchSpec) error {
	if strings.TrimSpace(spec.SessionName) == "" {
		return fmt.Errorf("tmux session name is required")
	}
	if len(spec.Command) == 0 {
		return fmt.Errorf("command is required")
	}
	if strings.TrimSpace(spec.CWD) == "" {
		return fmt.Errorf("command working directory is required")
	}
	if len(spec.Env) > 0 {
		if err := c.applySessionEnvironment(ctx, spec.SessionName, spec.Env, spec.Scrub); err != nil {
			return err
		}
	}
	command, err := ShellCommand(spec.Command)
	if err != nil {
		return err
	}
	if spec.ReuseAgentWindow {
		target := spec.SessionName + ":agent"
		exists, err := c.windowExists(ctx, spec.SessionName, "agent")
		if err != nil {
			return err
		}
		if exists {
			_, err = c.run(ctx, []string{"respawn-pane", "-k", "-c", spec.CWD, "-t", target, command}, windowEnv(spec.Env))
			return err
		}
		_, err = c.run(ctx, []string{"new-window", "-t", spec.SessionName + ":", "-n", "agent", "-c", spec.CWD, command}, windowEnv(spec.Env))
		return err
	}
	name := strings.TrimSpace(spec.WindowName)
	if name == "" {
		name = "agent"
	}
	_, err = c.run(ctx, []string{"new-window", "-t", spec.SessionName + ":", "-n", name, "-c", spec.CWD, command}, windowEnv(spec.Env))
	return err
}

// windowEnv is the environment of a tmux command that starts a process. tmux
// gives a new pane the PATH of the client that asked for it, not the
// session's, so the client must run with the PATH the pane should have.
func windowEnv(env map[string]string) []string {
	path, ok := env["PATH"]
	if !ok {
		return nil
	}
	return mergeEnv(os.Environ(), map[string]string{"PATH": path})
}

func ShellCommand(argv []string) (string, error) {
	if len(argv) == 0 {
		return "", fmt.Errorf("command is empty")
	}
	parts := make([]string, len(argv))
	for i, arg := range argv {
		parts[i] = shellQuote(arg)
	}
	return strings.Join(parts, " "), nil
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("_@%+=:,./-", r))
	}) == -1 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func (c Client) windowExists(ctx context.Context, session, name string) (bool, error) {
	out, err := c.run(ctx, []string{"list-windows", "-t", session, "-F", "#{window_name}"}, nil)
	if err != nil {
		return false, err
	}
	for _, window := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(window) == name {
			return true, nil
		}
	}
	return false, nil
}

func (c Client) ListSessions(ctx context.Context) ([]string, error) {
	out, err := c.run(ctx, []string{"list-sessions", "-F", "#{session_name}"}, nil)
	if err != nil {
		message := strings.ToLower(err.Error())
		if isExitError(err) && (strings.Contains(message, "no server running") || strings.Contains(message, "no sessions")) {
			return []string{}, nil
		}
		return nil, err
	}
	sessions := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			sessions = append(sessions, name)
		}
	}
	sort.Strings(sessions)
	return sessions, nil
}

func (c Client) KillSession(ctx context.Context, name string) error {
	_, err := c.run(ctx, []string{"kill-session", "-t", name}, nil)
	return err
}

func (c Client) CurrentSession(ctx context.Context) (string, error) {
	out, err := c.run(ctx, []string{"display-message", "-p", "#S"}, nil)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (c Client) PaneInfo(ctx context.Context, target string) (PaneInfo, error) {
	if strings.TrimSpace(target) == "" {
		return PaneInfo{}, fmt.Errorf("tmux target is required")
	}
	format := strings.Join([]string{"#{session_name}", "#{window_name}", "#{pane_id}", "#{pane_index}", "#{pane_pid}", "#{pane_current_command}", "#{pane_current_path}"}, "\t")
	out, err := c.run(ctx, []string{"display-message", "-p", "-t", target, format}, nil)
	if err != nil {
		return PaneInfo{}, err
	}
	return parsePaneInfo(strings.TrimRight(string(out), "\n"))
}

// ListPanes returns every pane from one tmux server call so observers do not
// fan out one subprocess per work item.
func (c Client) ListPanes(ctx context.Context) ([]PaneInfo, error) {
	format := strings.Join([]string{"#{session_name}", "#{window_name}", "#{pane_id}", "#{pane_index}", "#{pane_pid}", "#{pane_current_command}", "#{pane_current_path}"}, "\t")
	out, err := c.run(ctx, []string{"list-panes", "-a", "-F", format}, nil)
	if err != nil {
		return nil, err
	}
	panes := []PaneInfo{}
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		pane, err := parsePaneInfo(line)
		if err != nil {
			return nil, err
		}
		panes = append(panes, pane)
	}
	return panes, nil
}

func parsePaneInfo(line string) (PaneInfo, error) {
	parts := strings.SplitN(line, "\t", 7)
	if len(parts) != 7 {
		return PaneInfo{}, fmt.Errorf("unexpected tmux pane info output %q", strings.TrimSpace(line))
	}
	pid := 0
	if strings.TrimSpace(parts[4]) != "" {
		_, _ = fmt.Sscanf(parts[4], "%d", &pid)
	}
	return PaneInfo{SessionName: parts[0], WindowName: parts[1], PaneID: parts[2], PaneIndex: parts[3], PanePID: pid, Command: parts[5], CurrentPath: parts[6]}, nil
}

func (c Client) run(ctx context.Context, args []string, env []string) ([]byte, error) {
	path := c.Path
	if path == "" {
		path = "tmux"
	}
	runner := c.Runner
	if runner == nil {
		runner = ExecRunner{}
	}
	out, err := runner.Run(ctx, path, args, env)
	if err != nil {
		text := strings.TrimSpace(string(out))
		if text != "" {
			return nil, fmt.Errorf("tmux %s: %s: %w", strings.Join(args, " "), text, err)
		}
		return nil, fmt.Errorf("tmux %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func mergeEnv(base []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return base
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, replace := extra[key]; replace {
			continue
		}
		seen[key] = true
		out = append(out, kv)
	}
	for _, key := range sortedKeys(extra) {
		if seen[key] {
			continue
		}
		out = append(out, key+"="+extra[key])
	}
	return out
}

func scrubSet(scrub []string) map[string]bool {
	set := make(map[string]bool, len(scrub))
	for _, key := range scrub {
		set[key] = true
	}
	return set
}

func envWithoutKeys(entries []string, scrub map[string]bool) []string {
	filtered := make([]string, 0, len(entries))
	for _, entry := range entries {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || scrub[key] {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func isExitError(err error) bool {
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return true
	}
	return strings.Contains(err.Error(), "exit status")
}

// SetPaneInput enables or disables keyboard input to a pane for every
// attached client. A disabled pane keeps rendering, so terminal clients can
// still observe a runtime that another client controls.
func (c Client) SetPaneInput(ctx context.Context, target string, enabled bool) error {
	flag := "-d"
	if enabled {
		flag = "-e"
	}
	_, err := c.run(ctx, []string{"select-pane", flag, "-t", target}, nil)
	return err
}

// PaneInputDisabled reports whether input to a pane is currently disabled.
func (c Client) PaneInputDisabled(ctx context.Context, target string) (bool, error) {
	out, err := c.run(ctx, []string{"display-message", "-p", "-t", target, "#{pane_input_off}"}, nil)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == "1", nil
}

// SessionClients lists the clients attached to a session. An absent server
// or session has no clients.
func (c Client) SessionClients(ctx context.Context, session string) ([]string, error) {
	out, err := c.run(ctx, []string{"list-clients", "-t", session, "-F", "#{client_name}"}, nil)
	if err != nil {
		message := strings.ToLower(err.Error())
		if isExitError(err) && (strings.Contains(message, "no server running") || strings.Contains(message, "can't find session") || strings.Contains(message, "no such session") || strings.Contains(message, "error connecting")) {
			return []string{}, nil
		}
		return nil, err
	}
	clients := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			clients = append(clients, name)
		}
	}
	return clients, nil
}

// DisplayMessage shows a transient status-line message to the clients of a
// session.
func (c Client) DisplayMessage(ctx context.Context, target, message string) error {
	_, err := c.run(ctx, []string{"display-message", "-t", target, message}, nil)
	return err
}
