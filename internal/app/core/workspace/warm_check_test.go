package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// claimsWorktreeStore lists fixed items and keeps worktrees in dir.
type claimsWorktreeStore struct {
	recordingStore
	dir   string
	items []model.Manifest
}

func (s *claimsWorktreeStore) WorktreesDir() string                       { return s.dir }
func (s *claimsWorktreeStore) ListManifests() ([]model.Manifest, []error) { return s.items, nil }

func worktreeRepository(t *testing.T) (repo, start string) {
	t.Helper()
	repo = t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	run("commit", "-q", "--allow-empty", "-m", "initial", "--author", "Test <test@example.test>")
	return repo, run("rev-parse", "HEAD")
}

func worktreeItem(repo, start, id, profile string) model.Manifest {
	return model.Manifest{ID: id, Repository: model.Repository{ID: "repo", RootAtCreation: filepath.Join(repo, ".git"), CreatedFromCommit: start}, Checkout: model.Checkout{Specification: model.CheckoutSpecification{Kind: model.WorkspaceKindManagedSlot, Branch: "wi/" + id, Executor: profile}}}
}

// A warm worktree whose filesystem went read-only is destroyed before a
// claim takes it; the claim gets a new slot, and a warning says why.
func TestUnwritableWarmWorktreeIsDestroyed(t *testing.T) {
	ctx := t.Context()
	repo, start := worktreeRepository(t)
	s := New(&worktreeStore{dir: t.TempDir()}, gitpkg.New("git"), nil, nil, nil, nil, nil)
	first, err := s.hostPool().assignSlot(ctx, worktreeItem(repo, start, "first", ""))
	if err != nil {
		t.Fatal(err)
	}
	broken := first.Manifest.Checkout.Claim.Path
	previous := probeSlot
	t.Cleanup(func() { probeSlot = previous })
	probeSlot = func(path string) error {
		if path == broken {
			return &os.PathError{Op: "mkdir", Path: path, Err: syscall.EROFS}
		}
		return previous(path)
	}
	second, err := s.hostPool().assignSlot(ctx, worktreeItem(repo, start, "second", ""))
	if err != nil {
		t.Fatal(err)
	}
	if path := second.Manifest.Checkout.Claim.Path; path == broken || second.Manifest.Checkout.Claim.Reuse != nil {
		t.Fatalf("the claim took the unwritable slot %s", path)
	}
	if _, err := os.Lstat(broken); !os.IsNotExist(err) {
		t.Fatalf("the unwritable slot remains: %v", err)
	}
	want := "warm slot " + filepath.Base(broken) + " had a read-only filesystem"
	if !slices.ContainsFunc(second.Warnings, func(w string) bool { return strings.Contains(w, want) && strings.Contains(w, "destroyed it") }) {
		t.Fatalf("warnings = %q, want %q", second.Warnings, want)
	}
	// The real probe passes on a writable slot and leaves nothing behind.
	fresh := second.Manifest.Checkout.Claim.Path
	if err := probeWritable(fresh); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(fresh)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".wi-probe") {
			t.Fatalf("the probe left %s", entry.Name())
		}
	}
}

// A release keeps its worktree warm while the repository's warm worktrees
// are under the releasing profile's warm limit, and destroys it beyond. A
// worktree a release kept counts as warm before its item is saved.
func TestWarmLimitOfWorktrees(t *testing.T) {
	ctx := t.Context()
	repo, start := worktreeRepository(t)
	st := &claimsWorktreeStore{dir: t.TempDir()}
	limit := 1
	s := New(st, gitpkg.New("git"), nil, nil, nil, nil, nil).WithPlacementProfiles(func(context.Context) (model.PlacementProfiles, error) {
		return model.PlacementProfiles{Profiles: []model.PlacementProfile{{Name: "box", Driver: "host", CheckoutMode: "worktree", Isolation: "none", WarmLimit: &limit}}}, nil
	})
	var items []model.Manifest
	for _, id := range []string{"a", "b", "c"} {
		assigned, err := s.hostPool().assignSlot(ctx, worktreeItem(repo, start, id, "box"))
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, assigned.Manifest)
		st.items = append(st.items, assigned.Manifest)
	}
	// c's slot is warm: a's release would exceed a limit of 1.
	st.items = items[:2]
	decision, err := s.decideWarmWorktree(ctx, items[0])
	if err != nil {
		t.Fatal(err)
	}
	decision.done()
	if decision.keep || !strings.Contains(decision.reason, "warm limit of 1") {
		t.Fatalf("beyond the limit: %+v", decision)
	}
	// Within a limit of 2, a's slot is kept; then b's release counts it,
	// though a's claim is not saved yet, and is beyond the limit.
	limit = 2
	decision, err = s.decideWarmWorktree(ctx, items[0])
	if err != nil || !decision.keep {
		t.Fatalf("within the limit: %+v %v", decision, err)
	}
	decision.done()
	decision, err = s.decideWarmWorktree(ctx, items[1])
	decision.done()
	if err != nil || decision.keep {
		t.Fatalf("a kept slot was not counted: %+v %v", decision, err)
	}
	// Once a's item is saved without its claim, it is still warm, and the
	// kept record is forgotten.
	st.items = items[1:2]
	if decision, err = s.decideWarmWorktree(ctx, items[1]); err != nil || decision.keep {
		t.Fatalf("after save: %+v %v", decision, err)
	}
	decision.done()
	if _, ok := parked.Load(items[0].Checkout.Claim.Path); ok {
		t.Fatal("the kept record of a saved release remains")
	}
	// A limit of 0 keeps none.
	limit = 0
	st.items = items
	if decision, err = s.decideWarmWorktree(ctx, items[2]); err != nil || decision.keep || !strings.Contains(decision.reason, "keeps no warm slots") {
		t.Fatalf("limit 0: %+v %v", decision, err)
	}
	decision.done()
}

// A pooled driver slot's release counts the profile's warm slots of the
// repository: other profiles', other repositories' and claimed slots do
// not count.
func TestWarmLimitOfDriverSlots(t *testing.T) {
	owner := "owner"
	m := model.Manifest{ID: "item", Repository: model.Repository{ID: "repo"}}
	repository := repositoryKey(m.Repository)
	slot := func(id string, mutate func(map[string]string)) slotprotocol.Slot {
		l := map[string]string{slotprotocol.LabelOwner: owner, slotprotocol.LabelSlot: id, slotprotocol.LabelRepository: repository, labelProfile: "box", labelPool: "pool"}
		if mutate != nil {
			mutate(l)
		}
		return slotprotocol.Slot{SlotID: id, Labels: l}
	}
	slots := []slotprotocol.Slot{
		slot("wi-own", nil),
		slot("wi-warm", nil),
		slot("wi-claimed", nil),
		slot("wi-other-profile", func(l map[string]string) { l[labelProfile] = "other" }),
		slot("wi-other-repository", func(l map[string]string) { l[slotprotocol.LabelRepository] = "elsewhere" }),
		slot("wi-unpooled", func(l map[string]string) { delete(l, labelPool) }),
	}
	m.Checkout.Claim = &model.WorkspaceClaim{ID: "claim", Placement: &model.Placement{Profile: "box", SlotID: "wi-own"}}
	holder := model.Manifest{ID: "holder", Checkout: model.Checkout{Claim: &model.WorkspaceClaim{ID: "held", Placement: &model.Placement{Driver: "docker", SlotID: "wi-claimed"}}}}
	limit := 1
	s := New(&claimsStore{items: []model.Manifest{m, holder}}, fakeGit{}, nil, nil, nil, nil, nil).WithPlacementRegistry(&placement.Registry{Owner: owner}).WithPlacementProfiles(func(context.Context) (model.PlacementProfiles, error) {
		return model.PlacementProfiles{Profiles: []model.PlacementProfile{{Name: "box", WarmLimit: &limit}}}, nil
	})
	backend := &placement.Backend{Native: listingDriver{slots: slots}}
	decision, err := s.decideWarmSlot(t.Context(), m, backend)
	decision.done()
	if err != nil || decision.keep || !strings.Contains(decision.reason, "wi-own") {
		t.Fatalf("limit 1 with one warm slot: %+v %v", decision, err)
	}
	limit = 2
	decision, err = s.decideWarmSlot(t.Context(), m, backend)
	decision.done()
	if err != nil || !decision.keep {
		t.Fatalf("limit 2 with one warm slot: %+v %v", decision, err)
	}
	// The default applies to a profile that sets none.
	if got := (model.PlacementProfile{}).WarmSlots(); got != model.DefaultWarmLimit {
		t.Fatalf("default = %d", got)
	}
}

// A slot operation that fails on a full or read-only filesystem names the
// slot and the likely cause; any failure while the host disk is nearly
// full says so.
func TestStorageFailuresAreExplained(t *testing.T) {
	note := ""
	s := New(&recordingStore{}, fakeGit{}, nil, nil, nil, nil, nil).WithDiskNote(func() string { return note })
	m := model.Manifest{Checkout: model.Checkout{Claim: &model.WorkspaceClaim{Slot: "slot-0001", Placement: &model.Placement{Driver: "apple", SlotID: "wi-01ab"}}}}
	inner := &PlacementReleaseError{Err: errors.New(`exec: open /wi/exec/1.pid: Read-only file system`)}
	err := s.explainFailure(m, inner)
	var storage *SlotStorageError
	var release *PlacementReleaseError
	if !errors.As(err, &storage) || !storage.ReadOnly || !errors.As(err, &release) || !strings.Contains(err.Error(), "slot wi-01ab has a read-only filesystem") || !strings.Contains(err.Error(), "full host disk") {
		t.Fatalf("read-only: %v", err)
	}
	if err := s.explainFailure(m, fmt.Errorf("write: %w", syscall.ENOSPC)); !errors.As(err, &storage) || storage.ReadOnly || !strings.Contains(err.Error(), "slot wi-01ab ran out of space") {
		t.Fatalf("full: %v", err)
	}
	if err := s.explainFailure(m, errors.New("checkout branch mismatch")); err.Error() != "checkout branch mismatch" {
		t.Fatalf("unrelated: %v", err)
	}
	note = "the host disk is nearly full (3 GB free)"
	err = s.explainFailure(m, errors.New("checkout branch mismatch"))
	if !strings.HasPrefix(err.Error(), note+"; checkout branch mismatch") {
		t.Fatalf("low disk: %v", err)
	}
	// Explained once, even through nested operations.
	if again := s.explainFailure(m, err); strings.Count(again.Error(), note) != 1 {
		t.Fatalf("noted twice: %v", again)
	}
	if err := s.explainFailure(m, errors.New("Read-only file system")); !strings.HasPrefix(err.Error(), note+"; slot wi-01ab") {
		t.Fatalf("low disk, read-only: %v", err)
	}
	// A worktree is named by its slot.
	host := model.Manifest{Checkout: model.Checkout{Claim: &model.WorkspaceClaim{Slot: "slot-0003", Placement: &model.Placement{Driver: "host"}}}}
	note = ""
	if err := s.explainFailure(host, errors.New("no space left on device")); !strings.Contains(err.Error(), "slot slot-0003 ran out of space") {
		t.Fatalf("worktree: %v", err)
	}
}

// rootDriver is a driver whose one slot is a host directory: Exec runs the
// request there, or fails as a driver whose filesystem went read-only.
type rootDriver struct {
	slotprotocol.Driver
	root      string
	execErr   error
	destroyed *bool
	// unstoppable: the driver does not declare stop.
	unstoppable bool
}

func (d rootDriver) Describe() slotprotocol.Description {
	return slotprotocol.Description{Name: "root", Capabilities: slotprotocol.Capabilities{Persistent: true, Stop: !d.unstoppable}}
}
func (d rootDriver) Stop(context.Context, json.RawMessage, json.RawMessage) error { return nil }
func (d rootDriver) Status(context.Context, json.RawMessage, json.RawMessage) (slotprotocol.Status, error) {
	return slotprotocol.Status{State: slotprotocol.StateRunning}, nil
}
func (d rootDriver) Create(context.Context, json.RawMessage, slotprotocol.CreateRequest) (slotprotocol.Slot, error) {
	return slotprotocol.Slot{SlotID: "wi-warm", Handle: json.RawMessage(`{}`), Root: d.root}, nil
}
func (d rootDriver) Exec(ctx context.Context, _ json.RawMessage, _ json.RawMessage, req slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	if d.execErr != nil {
		return 0, d.execErr
	}
	cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = req.Dir, stdio.Stdin, stdio.Stdout, stdio.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}
func (d rootDriver) Destroy(context.Context, json.RawMessage, json.RawMessage) error {
	*d.destroyed = true
	return nil
}

// A warm driver slot is checked before a claim takes it: one whose root
// cannot be written, or whose driver fails on a read-only filesystem, is
// destroyed, with a reason that says so; a writable one is taken, and the
// check leaves nothing behind.
func TestWarmDriverSlotIsCheckedBeforeTaken(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes in read-only directories")
	}
	parkedSlot := func(t *testing.T) string {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, CloneCheckoutDir, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, releasedMarker), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return root
	}
	m := model.Manifest{ID: "item", Checkout: model.Checkout{Claim: &model.WorkspaceClaim{ID: "claim", Placement: &model.Placement{SlotID: "wi-warm", Handle: json.RawMessage(`{}`), Reused: true}}}}
	s := New(&recordingStore{}, fakeGit{}, nil, nil, nil, nil, nil)
	take := func(d rootDriver) (bool, string, bool) {
		destroyed := false
		d.destroyed = &destroyed
		_, taken, reason, err := s.takeWarmSlot(t.Context(), m, &placement.Backend{Native: d}, slotprotocol.CreateRequest{SlotID: "wi-warm"})
		if err != nil {
			t.Fatal(err)
		}
		return taken, reason, destroyed
	}

	readOnly := parkedSlot(t)
	if err := os.Chmod(filepath.Join(readOnly, CloneCheckoutDir, ".git"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(readOnly, CloneCheckoutDir, ".git"), 0o700) })
	if taken, reason, destroyed := take(rootDriver{root: readOnly}); taken || !destroyed || !strings.Contains(reason, "could not be written") || !strings.Contains(reason, "cannot write in "+CloneCheckoutDir+"/.git") {
		t.Fatalf("an unwritable slot: taken %v destroyed %v reason %q", taken, destroyed, reason)
	}
	if exists, _ := filepath.Glob(filepath.Join(readOnly, claimMarker)); len(exists) != 0 {
		t.Fatal("an unwritable slot was claimed")
	}

	failing := rootDriver{root: parkedSlot(t), execErr: errors.New("open /wi/exec/42.pid: Read-only file system")}
	if taken, reason, destroyed := take(failing); taken || !destroyed || !strings.HasPrefix(reason, "had a read-only filesystem") {
		t.Fatalf("a read-only slot: taken %v destroyed %v reason %q", taken, destroyed, reason)
	}

	if taken, reason, destroyed := take(rootDriver{root: parkedSlot(t), unstoppable: true}); taken || !destroyed || !strings.Contains(reason, "cannot stop it") {
		t.Fatalf("a slot whose driver cannot stop it: taken %v destroyed %v reason %q", taken, destroyed, reason)
	}

	writable := parkedSlot(t)
	if taken, reason, destroyed := take(rootDriver{root: writable}); !taken || destroyed || reason != "" {
		t.Fatalf("a writable slot: taken %v destroyed %v reason %q", taken, destroyed, reason)
	}
	for _, dir := range []string{".", CloneCheckoutDir, CloneCheckoutDir + "/.git"} {
		if probes, _ := filepath.Glob(filepath.Join(writable, dir, ".wi-probe-*")); len(probes) != 0 {
			t.Fatalf("the check left %v", probes)
		}
	}
	if claim, err := os.ReadFile(filepath.Join(writable, claimMarker)); err != nil || string(claim) != "claim" {
		t.Fatalf("claim marker = %q %v", claim, err)
	}
}
