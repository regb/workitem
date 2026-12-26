// Package directory runs slots on the host. It does not enforce isolation.
// Slot lifecycle manages driver metadata and the processes of the slot's
// execs, never shared Git worktrees.
package directory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/regb/workitem/internal/slotdrivers/processgroups"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

const Name = "directory"

// Config names the trusted directory holding driver metadata and per-slot roots.
type Config struct {
	Dir string `json:"dir"`
}
type handle struct {
	Slot string `json:"slot"`
}
type record struct {
	Owner  string            `json:"owner"`
	Labels map[string]string `json:"labels"`
}

type Driver struct{}

var _ slotprotocol.Driver = Driver{}

func (Driver) Describe() slotprotocol.Description {
	return slotprotocol.Description{Name: Name, Version: "2", Settings: []slotprotocol.Setting{{Name: "dir", Type: slotprotocol.TypeString, Description: "The directory holding the slots", Required: true}}, Capabilities: slotprotocol.Capabilities{Mount: true, Stop: true, Persistent: true, Sockets: true, Isolation: "none"}}
}

func decode(raw json.RawMessage, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}
func parseConfig(raw json.RawMessage) (Config, error) {
	var c Config
	if err := decode(raw, &c); err != nil {
		return c, fmt.Errorf("directory config: %w", err)
	}
	if !filepath.IsAbs(c.Dir) || strings.ContainsRune(c.Dir, 0) {
		return c, fmt.Errorf("directory config: dir must be an absolute path")
	}
	c.Dir = filepath.Clean(c.Dir)
	return c, nil
}
func (Driver) ValidateConfig(_ context.Context, raw json.RawMessage) error {
	_, err := parseConfig(raw)
	return err
}

// openBase fences all metadata access beneath the configured directory.
// A directory lock serializes mutations across driver processes as well as Go callers.
func openBase(ctx context.Context, raw json.RawMessage, create bool) (*os.Root, func(), error) {
	c, err := parseConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	if create {
		if err = os.MkdirAll(c.Dir, 0700); err != nil {
			return nil, nil, err
		}
	}
	root, err := os.OpenRoot(c.Dir)
	if err != nil {
		return nil, nil, err
	}
	file, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			file.Close()
			root.Close()
			return nil, nil, err
		}
		select {
		case <-ctx.Done():
			file.Close()
			root.Close()
			return nil, nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return root, func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); file.Close(); root.Close() }, nil
}
func parseHandle(raw json.RawMessage) (string, error) {
	var h handle
	if err := decode(raw, &h); err != nil {
		return "", fmt.Errorf("invalid directory handle: %w", err)
	}
	if err := slotprotocol.ValidSlotID(h.Slot); err != nil {
		return "", err
	}
	return h.Slot, nil
}
func openSlot(root *os.Root, id string) (*os.Root, error) {
	info, err := root.Lstat(id)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("slot metadata is not a directory")
	}
	return root.OpenRoot(id)
}
func read(root *os.Root) (record, error) {
	var r record
	f, err := root.OpenFile("slot.json", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return r, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return r, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return r, fmt.Errorf("invalid slot metadata file")
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return r, err
	}
	if err = decode(data, &r); err != nil {
		return r, err
	}
	if r.Owner == "" {
		return r, fmt.Errorf("slot record has no owner")
	}
	return r, nil
}
func describe(root *os.Root, id string, r record) (slotprotocol.Slot, error) {
	info, err := root.Lstat("root")
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	if !info.IsDir() {
		return slotprotocol.Slot{}, fmt.Errorf("slot root is not a directory")
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root.Name(), "root"))
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	h, _ := json.Marshal(handle{Slot: id})
	return slotprotocol.Slot{Handle: h, SlotID: id, Root: path, Platform: slotprotocol.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}, Labels: r.Labels}, nil
}
func (Driver) Create(ctx context.Context, raw json.RawMessage, request slotprotocol.CreateRequest) (slotprotocol.Slot, error) {
	empty := slotprotocol.Slot{}
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationCreate, Create: &request}).Validate(); err != nil {
		return empty, err
	}
	for _, m := range request.Mounts {
		if m.ReadOnly {
			return empty, fmt.Errorf("host driver cannot enforce read-only mounts")
		}
	}
	base, close, err := openBase(ctx, raw, true)
	if err != nil {
		return empty, err
	}
	defer close()
	err = base.Mkdir(request.SlotID, 0700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return empty, err
	}
	root, err := openSlot(base, request.SlotID)
	if err != nil {
		return empty, err
	}
	defer root.Close()
	r, err := read(root)
	if err == nil {
		if r.Owner != request.Owner {
			return empty, fmt.Errorf("slot %s belongs to another owner", request.SlotID)
		}
		return describe(root, request.SlotID, r)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return empty, err
	}
	if err = root.Mkdir("root", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return empty, err
	}
	labels := map[string]string{}
	for k, v := range request.Labels {
		if k != slotprotocol.LabelItem && k != slotprotocol.LabelGeneration {
			labels[k] = v
		}
	}
	labels[slotprotocol.LabelOwner] = request.Owner
	labels[slotprotocol.LabelSlot] = request.SlotID

	r = record{Owner: request.Owner, Labels: labels}
	// O_EXCL refuses pre-existing links or interrupted records rather than overwriting them.
	f, err := root.OpenFile("slot.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return empty, err
	}
	err = json.NewEncoder(f).Encode(r)
	if err == nil {
		err = f.Sync()
	}
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err != nil {
		return empty, err
	}
	return describe(root, request.SlotID, r)
}
func withSlot(ctx context.Context, raw, h json.RawMessage, fn func(*os.Root) error) error {
	id, err := parseHandle(h)
	if err != nil {
		return err
	}
	base, close, err := openBase(ctx, raw, false)
	if err != nil {
		return err
	}
	defer close()
	root, err := openSlot(base, id)
	if err != nil {
		return err
	}
	defer root.Close()
	return fn(root)
}
func stopped(root *os.Root) (bool, error) {
	_, err := root.Lstat("stopped")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
func (Driver) Status(ctx context.Context, raw, h json.RawMessage) (slotprotocol.Status, error) {
	status := slotprotocol.Status{State: slotprotocol.StateRunning}
	err := withSlot(ctx, raw, h, func(root *os.Root) error {
		if _, err := read(root); err != nil {
			return err
		}
		stop, err := stopped(root)
		if stop {
			status.State = slotprotocol.StateStopped
		}
		return err
	})
	if errors.Is(err, os.ErrNotExist) {
		return slotprotocol.Status{State: slotprotocol.StateMissing}, nil
	}
	return status, err
}
func (Driver) Start(ctx context.Context, raw, h json.RawMessage) error {
	return withSlot(ctx, raw, h, func(root *os.Root) error {
		if _, err := read(root); err != nil {
			return err
		}
		err := root.Remove("stopped")
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	})
}

// Stop marks the slot stopped, then ends the process groups of its execs
// and of what they left running. Its files stay.
func (Driver) Stop(ctx context.Context, raw, h json.RawMessage) error {
	return withSlot(ctx, raw, h, func(root *os.Root) error {
		if _, err := read(root); err != nil {
			return err
		}
		f, err := root.OpenFile("stopped", os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return processgroups.End(ctx, root.Name())
	})
}

// removeTree uses only Go 1.24 Root operations, and never follows a symlink.
func removeTree(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		sub, err := root.OpenRoot(name)
		if err != nil {
			return err
		}
		f, err := sub.Open(".")
		if err != nil {
			sub.Close()
			return err
		}
		entries, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			sub.Close()
			return err
		}
		for _, entry := range entries {
			if err = removeTree(sub, entry.Name()); err != nil {
				sub.Close()
				return err
			}
		}
		sub.Close()
	}
	return root.Remove(name)
}
func (Driver) Destroy(ctx context.Context, raw, h json.RawMessage) error {
	id, err := parseHandle(h)
	if err != nil {
		return err
	}
	base, close, err := openBase(ctx, raw, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer close()
	// Refuse a symlink in place of a slot, including links inside the base.
	root, err := openSlot(base, id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// Marked stopped first, no exec starts in it meanwhile.
	if f, err := root.OpenFile("stopped", os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0600); err == nil {
		f.Close()
	}
	if err := processgroups.End(ctx, root.Name()); err != nil {
		root.Close()
		return err
	}
	err = root.Remove("slot.json")
	root.Close()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return removeTree(base, id)
}
func (Driver) List(ctx context.Context, raw json.RawMessage, owner string) ([]slotprotocol.Slot, error) {
	if strings.TrimSpace(owner) == "" {
		return nil, fmt.Errorf("list requires an owner")
	}
	base, close, err := openBase(ctx, raw, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer close()
	f, err := base.Open(".")
	if err != nil {
		return nil, err
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	slots := []slotprotocol.Slot{}
	for _, entry := range entries {
		if !entry.IsDir() || slotprotocol.ValidSlotID(entry.Name()) != nil {
			continue
		}
		root, err := openSlot(base, entry.Name())
		if err != nil {
			return nil, err
		}
		r, err := read(root)
		if errors.Is(err, os.ErrNotExist) {
			root.Close()
			continue
		}
		if err != nil {
			root.Close()
			return nil, err
		}
		if r.Owner == owner {
			s, err := describe(root, entry.Name(), r)
			if err != nil {
				root.Close()
				return nil, err
			}
			slots = append(slots, s)
		}
		root.Close()
	}
	return slots, nil
}
func (Driver) Exec(ctx context.Context, raw, h json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationExec, Handle: h, Exec: &request}).Validate(); err != nil {
		return 0, err
	}
	if request.TTY {
		return 0, fmt.Errorf("host driver does not allocate terminals")
	}
	state := ""
	running := func(root *os.Root) error {
		if _, err := read(root); err != nil {
			return err
		}
		stop, err := stopped(root)
		if stop {
			return fmt.Errorf("slot is not running")
		}
		state = root.Name()
		return err
	}
	err := withSlot(ctx, raw, h, running)
	if errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("slot is not running")
	}
	if err != nil {
		return 0, err
	}
	if err = ctx.Err(); err != nil {
		return 0, err
	}
	cmd := exec.Command(request.Argv[0], request.Argv[1:]...)
	if request.Argv0 != "" {
		cmd.Args[0] = request.Argv0
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	if request.StopProcessGroup {
		cmd.WaitDelay = 100 * time.Millisecond
	}
	cmd.Dir = request.Dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	for k, v := range request.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.Stdin, stdio.Stdout, stdio.Stderr
	if err = cmd.Start(); err != nil {
		return 0, err
	}
	// A stop marks the slot before it ends the tracked groups: an exec
	// racing it is ended by it, or sees the mark here.
	if err = processgroups.Track(state, cmd.Process.Pid); err == nil {
		err = withSlot(context.WithoutCancel(ctx), raw, h, running)
	}
	if err != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		_ = processgroups.Settle(state, cmd.Process.Pid)
		return 0, fmt.Errorf("track the slot's process: %w", err)
	}
	// Best effort, as the exec itself is over.
	defer func() { _ = processgroups.Settle(state, cmd.Process.Pid) }()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		// Even if the leader exits, descendants may ignore SIGTERM.
		timer := time.NewTimer(time.Second)
		<-timer.C
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		return 0, ctx.Err()
	}
	if request.StopProcessGroup {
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
