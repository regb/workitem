package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/regb/workitem/internal/slotdrivers/directory"
	"github.com/regb/workitem/internal/slotdrivers/processgroups"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/ttysession"
	"golang.org/x/sys/unix"
)

// Isolation is what the sandbox drivers declare.
const Isolation = "process"

// Names of the two drivers.
const (
	Seatbelt = "seatbelt"
	Bwrap    = "bwrap"
)

// Directories in a slot's root.
const (
	HomeDir = "home"
	TmpDir  = "tmp"
)

// Driver is one sandbox driver. Its lifecycle is the directory driver's;
// its exec runs the process under the platform's enclosure.
type Driver struct {
	Name string
	// OS is the platform the driver runs on.
	OS string
	// DefaultDir holds slots when the profile names none.
	DefaultDir string
	// Tool is the enclosing executable: sandbox-exec or bwrap. Empty finds
	// it: SandboxExec on macOS, bwrap on SearchPath on Linux.
	Tool string
	// SearchPath is the PATH executables are looked up on when a slot is
	// created: the daemon's. Empty uses this process's.
	SearchPath string
	// Protected are host paths no profile setting may grant.
	Protected Protected
}

func (d Driver) searchPath() string {
	if d.SearchPath != "" {
		return d.SearchPath
	}
	return os.Getenv("PATH")
}

var _ slotprotocol.Driver = Driver{}

// NewSeatbelt and NewBwrap return the built-in drivers.
func NewSeatbelt(defaultDir string) Driver {
	return Driver{Name: Seatbelt, OS: "darwin", DefaultDir: defaultDir}
}
func NewBwrap(defaultDir string) Driver {
	return Driver{Name: Bwrap, OS: "linux", DefaultDir: defaultDir}
}

// Available reports whether the driver can run on this host, and why not.
func (d Driver) Available() error {
	if runtime.GOOS != d.OS {
		return fmt.Errorf("slot driver %s runs on %s, not %s", d.Name, d.OS, runtime.GOOS)
	}
	_, err := d.tool()
	return err
}

func (d Driver) tool() (string, error) {
	if d.Tool != "" {
		return d.Tool, nil
	}
	if d.Name == Seatbelt {
		if _, err := os.Stat(SandboxExec); err != nil {
			return "", fmt.Errorf("seatbelt needs %s: %w", SandboxExec, err)
		}
		return SandboxExec, nil
	}
	path, err := d.find("bwrap")
	if err != nil {
		return "", fmt.Errorf("bwrap needs bubblewrap on PATH: %w", err)
	}
	return path, nil
}

// find looks a program up on SearchPath.
func (d Driver) find(name string) (string, error) {
	for _, dir := range filepath.SplitList(d.searchPath()) {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && filepath.IsAbs(candidate) && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s: %w", name, exec.ErrNotFound)
}

func (d Driver) Describe() slotprotocol.Description {
	return slotprotocol.Description{Name: d.Name, Version: "1", Settings: settings, Capabilities: slotprotocol.Capabilities{Sockets: true, Stop: true, Persistent: true, TTY: true, Isolation: Isolation}}
}

func (d Driver) config(raw json.RawMessage) (Config, error) {
	return ParseConfig(raw, d.DefaultDir)
}

// lifecycle is the directory driver's configuration for a sandbox config.
func lifecycle(c Config) json.RawMessage {
	raw, _ := json.Marshal(directory.Config{Dir: c.Dir})
	return raw
}

func (d Driver) ValidateConfig(ctx context.Context, raw json.RawMessage) error {
	c, err := d.config(raw)
	if err != nil {
		return err
	}
	if err := d.Protected.Check(c); err != nil {
		return err
	}
	if err := d.Available(); err != nil || d.Name != Bwrap {
		return err
	}
	tool, err := d.tool()
	if err != nil {
		return err
	}
	return d.tryBwrap(ctx, tool, Policy{Network: c.NetworkRule(), Localhost: c.Localhost})
}

// meta is the driver's state for one slot, in DIR/SLOT/sandbox: what was
// resolved when the slot was created, so every exec runs the same tools.
type meta struct {
	// PATH the executables were resolved on.
	PATH        string       `json:"path"`
	Executables []Executable `json:"executables"`
	// Tools are the program directories a slot that runs the system's
	// programs may run from: none when the profile lists its executables.
	Tools tools `json:"tools,omitzero"`
}

type slotPaths struct {
	id, base, root, state, bin string
}

func paths(c Config, id string) (slotPaths, error) {
	if err := slotprotocol.ValidSlotID(id); err != nil {
		return slotPaths{}, err
	}
	base := filepath.Join(c.Dir, id)
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		return slotPaths{}, err
	}
	return slotPaths{id: id, base: resolved, root: filepath.Join(resolved, "root"), state: filepath.Join(resolved, "sandbox"), bin: filepath.Join(resolved, "sandbox", "bin")}, nil
}

func handleID(raw json.RawMessage) (string, error) {
	var h struct {
		Slot string `json:"slot"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&h); err != nil {
		return "", fmt.Errorf("invalid sandbox handle: %w", err)
	}
	return h.Slot, slotprotocol.ValidSlotID(h.Slot)
}

func (d Driver) Create(ctx context.Context, raw json.RawMessage, request slotprotocol.CreateRequest) (slotprotocol.Slot, error) {
	c, err := d.config(raw)
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	if err := d.Available(); err != nil {
		return slotprotocol.Slot{}, err
	}
	if len(request.Mounts) > 0 {
		return slotprotocol.Slot{}, fmt.Errorf("slot driver %s holds a clone of its own and mounts nothing", d.Name)
	}
	slot, err := (directory.Driver{}).Create(ctx, lifecycle(c), request)
	if err != nil {
		return slot, err
	}
	p, err := paths(c, request.SlotID)
	if err != nil {
		return slot, err
	}
	if err := d.prepare(ctx, c, p); err != nil {
		return slotprotocol.Slot{}, err
	}
	slot.Root = p.root
	return slot, nil
}

// prepare makes the slot's home and tmp directories, links the configured
// home files, resolves the executables and links them in bin. It runs on
// every create, so a retried create finishes an interrupted one.
func (d Driver) prepare(ctx context.Context, c Config, p slotPaths) error {
	if err := os.Mkdir(p.state, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	unlock, err := lock(p.state)
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.Mkdir(p.bin, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	for _, dir := range []string{HomeDir, TmpDir} {
		if err := ensureDirIn(p.root, dir); err != nil {
			return err
		}
	}
	if err := d.gitIdentity(ctx, filepath.Join(p.root, HomeDir)); err != nil {
		return fmt.Errorf("git identity: %w", err)
	}
	for _, name := range sortedKeys(c.Home) {
		if err := linkIn(p.root, HomeDir+"/"+name, c.Home[name]); err != nil {
			return fmt.Errorf("link home file %s: %w", name, err)
		}
	}
	m := meta{PATH: d.searchPath()}
	resolver := Resolver{PATH: m.PATH}
	if c.SystemExecutables() {
		m.Tools = d.findTools(m.PATH)
		resolver.Covered = m.Tools.Dirs
	}
	// The profile's executables come first: one named like a default
	// replaces it.
	names := append(append([]string(nil), c.Executables...), defaultExecutables()...)
	seen := map[string]bool{}
	for _, name := range names {
		executable, err := resolver.Resolve(ctx, name)
		if errors.Is(err, exec.ErrNotFound) && !containsString(c.Executables, name) {
			continue
		}
		if err != nil {
			return fmt.Errorf("executable %s: %w", name, err)
		}
		if seen[executable.Name] {
			continue
		}
		seen[executable.Name] = true
		m.Executables = append(m.Executables, executable)
		if err := link(p.bin, executable.Name, executable.Path); err != nil {
			return err
		}
	}
	// The programs of the PATH directories inside the home directory, one
	// by one, after the named ones.
	for _, executable := range d.homeTools(ctx, resolver, m.Tools.Home) {
		if seen[executable.Name] {
			continue
		}
		seen[executable.Name] = true
		m.Executables = append(m.Executables, executable)
		if err := link(p.bin, executable.Name, executable.Path); err != nil {
			return err
		}
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(p.state, "meta.json"), data)
}

// defaultExecutables adds the system shells, which wi's own commands name
// by path, to the names looked up on PATH.
func defaultExecutables() []string {
	out := []string{}
	for _, shell := range []string{"/bin/sh", "/bin/bash", "/bin/zsh"} {
		if _, err := os.Stat(shell); err == nil {
			out = append(out, shell)
		}
	}
	return append(out, DefaultExecutables...)
}

func containsString(list []string, value string) bool {
	for _, entry := range list {
		if entry == value {
			return true
		}
	}
	return false
}

func readMeta(p slotPaths) (meta, error) {
	var m meta
	data, err := os.ReadFile(filepath.Join(p.state, "meta.json"))
	if err != nil {
		return m, fmt.Errorf("sandbox slot %s is not prepared: %w", p.id, err)
	}
	return m, json.Unmarshal(data, &m)
}

func (d Driver) Status(ctx context.Context, raw, h json.RawMessage) (slotprotocol.Status, error) {
	c, err := d.config(raw)
	if err != nil {
		return slotprotocol.Status{}, err
	}
	return (directory.Driver{}).Status(ctx, lifecycle(c), h)
}
func (d Driver) Start(ctx context.Context, raw, h json.RawMessage) error {
	c, err := d.config(raw)
	if err != nil {
		return err
	}
	return (directory.Driver{}).Start(ctx, lifecycle(c), h)
}

// Stop marks the slot stopped, then ends the process groups of its execs and
// of what they left running.
func (d Driver) Stop(ctx context.Context, raw, h json.RawMessage) error {
	c, err := d.config(raw)
	if err != nil {
		return err
	}
	if err := (directory.Driver{}).Stop(ctx, lifecycle(c), h); err != nil {
		return err
	}
	return d.endGroups(ctx, c, h)
}
func (d Driver) Destroy(ctx context.Context, raw, h json.RawMessage) error {
	c, err := d.config(raw)
	if err != nil {
		return err
	}
	// Marked stopped first, no exec starts in it meanwhile. A slot that
	// cannot be marked, such as a damaged one, is destroyed all the same.
	_ = (directory.Driver{}).Stop(ctx, lifecycle(c), h)
	if err := d.endGroups(ctx, c, h); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return (directory.Driver{}).Destroy(ctx, lifecycle(c), h)
}

// endGroups ends the slot's tracked process groups.
func (d Driver) endGroups(ctx context.Context, c Config, h json.RawMessage) error {
	id, err := handleID(h)
	if err != nil {
		return err
	}
	p, err := paths(c, id)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(p.state); err != nil {
		return err
	}
	return processgroups.End(ctx, p.state)
}
func (d Driver) List(ctx context.Context, raw json.RawMessage, owner string) ([]slotprotocol.Slot, error) {
	c, err := d.config(raw)
	if err != nil {
		return nil, err
	}
	slots, err := (directory.Driver{}).List(ctx, lifecycle(c), owner)
	for i := range slots {
		// The directory driver reports DIR/SLOT/root already.
		slots[i].Root = filepath.Clean(slots[i].Root)
	}
	return slots, err
}

// Exec runs one process in the slot under its policy.
func (d Driver) Exec(ctx context.Context, raw, h json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationExec, Handle: h, Exec: &request}).Validate(); err != nil {
		return 0, err
	}
	c, err := d.config(raw)
	if err != nil {
		return 0, err
	}
	tool, err := d.tool()
	if err != nil {
		return 0, err
	}
	status, err := d.Status(ctx, raw, h)
	if err != nil {
		return 0, err
	}
	if status.State != slotprotocol.StateRunning {
		return 0, fmt.Errorf("slot is not running")
	}
	id, err := handleID(h)
	if err != nil {
		return 0, err
	}
	p, err := paths(c, id)
	if err != nil {
		return 0, err
	}
	if d.Name == Bwrap && request.Terminals && !c.TerminalsAllowed() {
		// Seatbelt refuses the devices; here every slot has its own.
		return 0, fmt.Errorf("the profile's terminals setting is off: agents in a terminal cannot run in its slots")
	}
	policy, env, err := d.prepareExec(ctx, c, p, request)
	if err != nil {
		return 0, err
	}
	policy.OwnTerminals = inheritedTerminals(stdio.Stdin, stdio.Stdout, stdio.Stderr)
	dir := request.Dir
	if dir == "" {
		dir = p.root
	}
	var argv []string
	switch d.Name {
	case Seatbelt:
		argv = seatbeltCommand(policy, request.Argv, request.Argv0, firstShell(policy))
	case Bwrap:
		if policy.Names, err = nameServers(policy, p.state); err != nil {
			return 0, err
		}
		if argv, err = d.networkCommand(policy); err != nil {
			return 0, err
		}
		argv = append(append(append(argv, tool), BwrapArgs(policy, dir, request.Argv0, request.TTY)...), request.Argv...)
	default:
		return 0, fmt.Errorf("unknown sandbox driver %q", d.Name)
	}
	if err = ctx.Err(); err != nil {
		return 0, err
	}
	return run(ctx, argv, env, dir, request, stdio, tracker{
		started: func(group int) error {
			if err := processgroups.Track(p.state, group); err != nil {
				return err
			}
			// A stop marks the slot before it ends the tracked groups.
			status, err := d.Status(context.WithoutCancel(ctx), raw, h)
			if err == nil && status.State != slotprotocol.StateRunning {
				err = fmt.Errorf("slot is not running")
			}
			return err
		},
		// Best effort, as the exec itself is over.
		exited: func(group int) { _ = processgroups.Settle(p.state, group) },
	})
}

// prepareExec resolves what this exec may reach and its environment.
func (d Driver) prepareExec(ctx context.Context, c Config, p slotPaths, request slotprotocol.ExecRequest) (Policy, []string, error) {
	unlock, err := lock(p.state)
	if err != nil {
		return Policy{}, nil, err
	}
	m, err := readMeta(p)
	if err != nil {
		unlock()
		return Policy{}, nil, err
	}
	executables := append([]Executable(nil), m.Executables...)
	resolver := Resolver{PATH: m.PATH}
	for _, grant := range request.Grants {
		if grant.Access != slotprotocol.GrantExecute {
			continue
		}
		executable, err := resolver.Resolve(ctx, grant.Path)
		if err != nil {
			unlock()
			return Policy{}, nil, fmt.Errorf("granted executable: %w", err)
		}
		executables = append(executables, executable)
		if err := link(p.bin, executable.Name, executable.Path); err != nil {
			unlock()
			return Policy{}, nil, err
		}
	}
	unlock()
	// The daemon's certificate bundles, read, their variables set: the
	// profile and the request may still set them otherwise.
	certificates := d.certificates()
	for _, name := range sortedKeys(certificates) {
		c.Read = append(c.Read[:len(c.Read):len(c.Read)], certificates[name])
	}
	policy, err := buildPolicy(c, p.root, p.bin, executables, request.Grants, request.Terminals)
	if err != nil {
		return policy, nil, err
	}
	policy.ToolDirs, policy.ToolLinks = m.Tools.Dirs, m.Tools.Links
	home, tmp := filepath.Join(p.root, HomeDir), filepath.Join(p.root, TmpDir)
	searchPath := append([]string{p.bin}, m.Tools.PATH...)
	env := map[string]string{
		"HOME": home, "TMPDIR": tmp,
		"PATH":  strings.Join(append(searchPath, "/usr/bin", "/bin", "/usr/sbin", "/sbin"), ":"),
		"SHELL": firstShell(policy),
	}
	if u, err := user.Current(); err == nil {
		env["USER"], env["LOGNAME"] = u.Username, u.Username
	}
	for name, path := range certificates {
		env[name] = path
	}
	expand := strings.NewReplacer("{root}", p.root, "{home}", home, "{tmp}", tmp)
	for name, value := range c.Environment {
		env[name] = expand.Replace(value)
	}
	for name, value := range request.Env {
		env[name] = value
	}
	out := make([]string, 0, len(env))
	for _, name := range sortedKeys(env) {
		out = append(out, name+"="+env[name])
	}
	return policy, out, nil
}

// firstShell is the slot's login shell: zsh, bash or sh, as granted.
func firstShell(p Policy) string {
	for _, name := range []string{"zsh", "bash", "sh"} {
		for _, executable := range p.Executables {
			if executable.Name == name {
				return executable.Path
			}
		}
	}
	return "/bin/sh"
}

// tracker is told of the process group an exec's process leads: when it
// started, where an error ends it, and when it exited.
type tracker struct {
	started func(group int) error
	exited  func(group int)
}

// run runs argv, stops it as the protocol requires, and returns its exit
// status.
func run(ctx context.Context, argv, env []string, dir string, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio, track tracker) (int, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Dir = env, dir
	// A process that keeps the caller's terminal stays in its process group,
	// which the terminal has in the foreground; it is stopped alone.
	group := !request.TTY
	if group {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	} else {
		// A terminal that is no process's yet, such as one an API client
		// drives, becomes the process's own, so its size changes reach it.
		cmd.SysProcAttr = ttysession.Attr(stdio.Stdin)
	}
	cmd.WaitDelay = 2 * time.Second
	if request.StopProcessGroup {
		cmd.WaitDelay = 100 * time.Millisecond
	}
	// Seatbelt checks access to an inherited regular file as it would an
	// open; streams through a pipe instead, so the caller's log files need
	// no grant. Terminals and pipes pass as they are.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pipeFile(stdio.Stdin), pipeWriter(stdio.Stdout), pipeWriter(stdio.Stderr)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	signal := func(sig syscall.Signal) {
		if group {
			_ = syscall.Kill(-cmd.Process.Pid, sig)
		} else {
			_ = cmd.Process.Signal(sig)
		}
	}
	if leader := group || (cmd.SysProcAttr != nil && cmd.SysProcAttr.Setsid); leader {
		if err := track.started(cmd.Process.Pid); err != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
			track.exited(cmd.Process.Pid)
			return 0, fmt.Errorf("track the slot's process: %w", err)
		}
		defer track.exited(cmd.Process.Pid)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		below := descendants(cmd.Process.Pid)
		signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(time.Second):
			signal(syscall.SIGKILL)
			<-done
		}
		// What bwrap and pasta run is in sessions and namespaces of its own,
		// which their end does not always end.
		for _, pid := range below {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if group {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return 0, ctx.Err()
	}
	if request.StopProcessGroup && group {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success() {
			err = nil
		}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return exit.ExitCode(), nil
	}
	return 0, err
}

type readerOnly struct{ io.Reader }
type writerOnly struct{ io.Writer }

func regular(value any) bool {
	file, ok := value.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode().IsRegular()
}
func pipeFile(r io.Reader) io.Reader {
	if r != nil && regular(r) {
		return readerOnly{r}
	}
	return r
}
func pipeWriter(w io.Writer) io.Writer {
	if w != nil && regular(w) {
		return writerOnly{w}
	}
	return w
}

// lock serializes changes to a slot's driver state across processes.
func lock(dir string) (func(), error) {
	file, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		file.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); file.Close() }, nil
}

// link points dir/name at target, replacing a previous link atomically.
// dir is the driver's own state, which no slot process can write.
func link(dir, name, target string) error {
	if name == "" || strings.ContainsRune(name, '/') || name == "." || name == ".." {
		return fmt.Errorf("invalid executable name %q", name)
	}
	path := filepath.Join(dir, name)
	if current, err := os.Readlink(path); err == nil && current == target {
		return nil
	}
	temporary := filepath.Join(dir, "."+name+".new")
	_ = os.Remove(temporary)
	if err := os.Symlink(target, temporary); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func writeFile(path string, data []byte) error {
	temporary := path + ".new"
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// ensureDirIn makes root/name, refusing a symbolic link in its place: the
// slot's root is writable from inside.
func ensureDirIn(root, name string) error {
	fd, err := openDirIn(root, name, true)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}

// openDirIn opens root/rel, a relative path of plain names, without
// following a link, making missing directories when create is set.
func openDirIn(root, rel string, create bool) (int, error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if rel == "" {
		return fd, nil
	}
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." {
			unix.Close(fd)
			return -1, fmt.Errorf("invalid path %q", rel)
		}
		if create {
			if err := unix.Mkdirat(fd, part, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
				unix.Close(fd)
				return -1, err
			}
		}
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return -1, fmt.Errorf("open %s in slot: %w", rel, err)
		}
		fd = next
	}
	return fd, nil
}

// linkIn makes root/rel a symbolic link to target unless it is one already.
// Something else in its place is left, and reported.
func linkIn(root, rel, target string) error {
	parent, name := filepath.Split(rel)
	fd, err := openDirIn(root, strings.TrimSuffix(parent, "/"), true)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		if st.Mode&unix.S_IFMT != unix.S_IFLNK {
			return fmt.Errorf("%s exists and is not a link", rel)
		}
		buf := make([]byte, 4096)
		n, err := unix.Readlinkat(fd, name, buf)
		if err == nil && string(buf[:n]) == target {
			return nil
		}
		if err := unix.Unlinkat(fd, name, 0); err != nil {
			return err
		}
	}
	return unix.Symlinkat(target, fd, name)
}
