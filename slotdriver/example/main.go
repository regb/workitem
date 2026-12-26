// Command example is a small, complete slot driver to start your own from.
//
// Its slots are directories of this machine, where a real driver would have
// machines of a provider. It isolates nothing and is of no other use. What a
// provider's driver changes is in the methods of machines; the rest is much
// the same for any provider that can run a command with its input, its
// output and its exit status.
//
// Build it, name it under [slot_drivers] in wi's configuration, and check it
// with the kit of slotdriver/slotdrivertest, as main_test.go does.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/regb/workitem/slotdriver/posixslot"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

func main() { slotprotocol.Main(context.Background(), driver{}, os.Args[1:]) }

type driver struct{}

// config is what a placement profile sets. A secret, such as a provider's
// API key, is not in it: see slotprotocol.SecretValue.
type config struct {
	Dir string `json:"dir"`
}

func (driver) Describe() slotprotocol.Description {
	return slotprotocol.Description{
		Name: "example", Version: "1",
		// A provider's machine is a container or a VM. Without Persistent and
		// Stop each claim gets a new slot, which is the simplest to get right.
		Capabilities: slotprotocol.Capabilities{Isolation: "none", TTY: true},
		Settings: []slotprotocol.Setting{
			{Name: "dir", Type: slotprotocol.TypeString, Description: "The directory holding the slots; keep it short", Required: true},
		},
	}
}

// machines is the provider, reached with one profile's settings.
type machines struct{ dir string }

// machine is what the provider knows of a slot: how it is found again.
type machine struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
}

func open(raw json.RawMessage) (machines, error) {
	var c config
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return machines{}, fmt.Errorf("example slot config: %w", err)
	}
	if !filepath.IsAbs(c.Dir) {
		return machines{}, errors.New("example slot config: dir must be an absolute path")
	}
	return machines{dir: filepath.Clean(c.Dir)}, nil
}

func (m machines) root(name string) string { return filepath.Join(m.dir, name, "root") }

// create makes a machine, or fails with os.ErrExist.
func (m machines) create(it machine) error {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(m.dir, it.Name), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(it)
	if err == nil {
		err = os.WriteFile(filepath.Join(m.dir, it.Name, "machine.json"), data, 0o600)
	}
	return err
}

// find returns the machine of that name, or nil when there is none: that a
// provider could not be asked is an error, never "none".
func (m machines) find(name string) (*machine, error) {
	data, err := os.ReadFile(filepath.Join(m.dir, name, "machine.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var it machine
	return &it, json.Unmarshal(data, &it)
}

func (m machines) list() ([]machine, error) {
	entries, err := os.ReadDir(m.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	found := []machine{}
	for _, entry := range entries {
		it, findErr := m.find(entry.Name())
		if findErr != nil {
			return nil, findErr
		}
		if it != nil {
			found = append(found, *it)
		}
	}
	return found, err
}

func (m machines) destroy(name string) error { return os.RemoveAll(filepath.Join(m.dir, name)) }

// command prepares the provider's client running argv in the machine, with a
// terminal when tty is set. This is the exec a provider must offer.
func (m machines) command(name string, tty bool, argv []string) *exec.Cmd {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = m.root(name), []string{"PATH=" + posixslot.SystemPath}
	// A command leads a process group, as one does in a container or over
	// SSH, so that what it leaves running can be stopped with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// script runs one of the driver's own scripts in the machine.
func (m machines) script(ctx context.Context, name string, stdin io.Reader, script string, args ...string) (string, error) {
	cmd := m.command(name, false, append([]string{"/bin/sh", "-c", script, "sh"}, args...))
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return "", err
	}
	defer context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })()
	if err := cmd.Wait(); err != nil {
		return "", fmt.Errorf("%w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return stdout.String(), nil
}

// handle is what wi keeps of a slot and gives back unchanged. It names the
// slot whatever the profile's settings have become.
type handle struct {
	Dir  string `json:"dir"`
	Name string `json:"name"`
}

func parse(raw json.RawMessage) (machines, string, error) {
	var h handle
	if err := json.Unmarshal(raw, &h); err != nil || !filepath.IsAbs(h.Dir) || slotprotocol.ValidSlotID(h.Name) != nil {
		return machines{}, "", errors.New("invalid example slot handle")
	}
	return machines{dir: h.Dir}, h.Name, nil
}

func (m machines) slot(it machine) slotprotocol.Slot {
	encoded, _ := json.Marshal(handle{Dir: m.dir, Name: it.Name})
	return slotprotocol.Slot{Handle: encoded, SlotID: it.Labels[slotprotocol.LabelSlot], Root: m.root(it.Name), Address: it.Name, Labels: it.Labels}
}

func (driver) ValidateConfig(_ context.Context, raw json.RawMessage) error {
	_, err := open(raw)
	return err
}

// Create is retried after a crash with the same slot ID, so the name comes
// from the ID, and a machine that is already there is the slot.
func (driver) Create(ctx context.Context, raw json.RawMessage, request slotprotocol.CreateRequest) (slotprotocol.Slot, error) {
	m, err := open(raw)
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	labels := map[string]string{}
	maps.Copy(labels, request.Labels)
	labels[slotprotocol.LabelOwner], labels[slotprotocol.LabelSlot] = request.Owner, request.SlotID
	it := machine{Name: request.SlotID, Labels: labels}
	switch err := m.create(it); {
	case errors.Is(err, os.ErrExist):
		found, err := m.find(it.Name)
		if err != nil {
			return slotprotocol.Slot{}, err
		}
		if found == nil || found.Labels[slotprotocol.LabelOwner] != request.Owner {
			return slotprotocol.Slot{}, fmt.Errorf("the machine %s exists and is not this slot", it.Name)
		}
		it = *found
	case err != nil:
		return slotprotocol.Slot{}, err
	}
	slot := m.slot(it)
	if err := os.MkdirAll(slot.Root, 0o700); err != nil {
		return slotprotocol.Slot{}, err
	}
	out, err := m.script(ctx, it.Name, nil, `umask 077; mkdir -p "$1" && uname -s -m`, slot.Root+"/.execs")
	if err != nil {
		return slotprotocol.Slot{}, fmt.Errorf("prepare the slot: %w", err)
	}
	slot.Platform, err = posixslot.ParsePlatform(out)
	return slot, err
}

func (driver) Status(_ context.Context, _, rawHandle json.RawMessage) (slotprotocol.Status, error) {
	m, name, err := parse(rawHandle)
	if err != nil {
		return slotprotocol.Status{}, err
	}
	found, err := m.find(name)
	switch {
	case err != nil:
		return slotprotocol.Status{}, err
	case found == nil:
		return slotprotocol.Status{State: slotprotocol.StateMissing}, nil
	}
	return slotprotocol.Status{State: slotprotocol.StateRunning, Address: name}, nil
}

var errNoStop = errors.New("an example slot lasts until it is destroyed")

func (driver) Start(context.Context, json.RawMessage, json.RawMessage) error { return errNoStop }
func (driver) Stop(context.Context, json.RawMessage, json.RawMessage) error  { return errNoStop }

func (driver) Destroy(_ context.Context, _, rawHandle json.RawMessage) error {
	m, name, err := parse(rawHandle)
	if err != nil {
		return err
	}
	return m.destroy(name)
}

// List finds this wi's slots by their owner label: it is how a slot that wi
// lost track of in a crash is found and destroyed.
func (driver) List(_ context.Context, raw json.RawMessage, owner string) ([]slotprotocol.Slot, error) {
	m, err := open(raw)
	if err != nil {
		return nil, err
	}
	found, err := m.list()
	slots := []slotprotocol.Slot{}
	for _, it := range found {
		if it.Labels[slotprotocol.LabelOwner] == owner {
			slots = append(slots, m.slot(it))
		}
	}
	return slots, err
}

// Exec leaves to posixslot what is the same for every client: passing the
// variables where no other user sees them, and stopping the process.
func (d driver) Exec(ctx context.Context, raw, rawHandle json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	m, name, err := parse(rawHandle)
	if err != nil {
		return 0, err
	}
	if status, err := d.Status(ctx, raw, rawHandle); err != nil || status.State != slotprotocol.StateRunning {
		return 0, errors.Join(fmt.Errorf("the slot %s is not running", name), err)
	}
	return posixslot.Exec{
		Request: request, Stdio: stdio,
		Records: m.root(name) + "/.execs",
		Dir:     request.Dir,
		Client: func(_ context.Context, argv []string) (*exec.Cmd, func(), error) {
			return m.command(name, request.TTY, argv), func() {}, nil
		},
		Script: func(ctx context.Context, stdin io.Reader, script string, args ...string) (string, error) {
			return m.script(ctx, name, stdin, script, args...)
		},
		// The status 255 is a client's that lost its connection, for one like
		// ssh. A client that does not tell its own failures apart sets
		// Confirmed instead.
		Failure: func(status int, stderr string) error {
			if status == slotprotocol.ExitDriverFailure {
				return errors.New("the connection to the slot was lost")
			}
			return nil
		},
		ClientGrace: 5 * time.Second,
	}.Run(ctx)
}
