package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// A driver slot whose driver's slots are reusable (they persist and can be
// stopped, see slotprotocol.Capabilities.Reusable) outlives its claim: release
// parks it (wi's files for the item removed, a release marker written, the
// slot stopped), and a later claim of the same pool
// takes it warm. The driver is the record of what exists: a warm slot is
// one the driver lists that no claim names, labelled with its pool when it
// was created. Collection destroys warm slots like any other unclaimed one.
//
// Pool labels wi attaches to a reusable driver slot.
const (
	// labelProfile names the placement profile the slot was made for.
	labelProfile = "wi.profile"
	// labelSettings is a digest of the driver, its settings and command:
	// a slot made from others is destroyed, never reused.
	labelSettings = "wi.settings"
	// labelEnvironment names the named environment its items held, with
	// its revision ("name@revision"), or "-" for none.
	labelEnvironment = "wi.environment"
	// labelPool is a digest of everything a slot must share with the claim
	// that takes it: repository, profile, settings, environment, mounts.
	labelPool = "wi.pool"
)

// Files wi keeps in a reusable slot's root to tell a clean release from a
// slot left behind.
const (
	// releasedMarker: the last claim released the slot through its checks.
	releasedMarker = ".wi-released"
	// claimMarker holds the ID of the claim that took the slot.
	claimMarker = ".wi-claim"
)

// slotStateDirs are wi's per-claim files in a slot's root: the
// conversation's copy, runtime and command directories, the uploaded wi
// and an interrupted clone. None is trusted by the next claim.
var slotStateDirs = []string{"conversation", "r", "c", "bin", CloneCheckoutDir + ".partial"}

// SlotEnvironment names an item's named environment for the pool key, as
// "name@revision", or "" when it holds none.
type SlotEnvironment func(ctx context.Context, m model.Manifest) (string, error)

// WithSlotEnvironment supplies the environment part of the pool key.
func (s *Service) WithSlotEnvironment(environment SlotEnvironment) *Service {
	s.slotEnvironment = environment
	return s
}

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:12])
}

// settingsDigest names the settings a slot is made from.
func settingsDigest(p *model.Placement) string {
	command, _ := json.Marshal(p.DriverCommand)
	return digest("settings", p.Driver, string(p.Config), string(command), p.CheckoutMode)
}

// poolLabels are the labels of a reusable slot for this claim.
func poolLabels(repositoryKey string, p *model.Placement, environment string, mounts []slotprotocol.Mount) map[string]string {
	if environment == "" {
		environment = "-"
	}
	encoded, _ := json.Marshal(mounts)
	settings := settingsDigest(p)
	return map[string]string{
		labelProfile:     p.Profile,
		labelSettings:    settings,
		labelEnvironment: environment,
		labelPool:        digest("pool", repositoryKey, p.Profile, settings, environment, string(encoded)),
	}
}

// retiredEnvironment reports a slot made under another revision of the
// claim's own environment: changing an environment retires its slots.
func retiredEnvironment(slot, claim string) bool {
	slotName, slotRevision, ok := strings.Cut(slot, "@")
	if !ok {
		return false
	}
	claimName, claimRevision, ok := strings.Cut(claim, "@")
	return ok && slotName == claimName && slotRevision != claimRevision
}

// warmChoice is the warm slot a claim takes, if any, and the warm slots it
// destroys: made from other settings or an older environment, or evicted to
// keep the profile's pool within its limit.
type warmChoice struct {
	chosen *slotprotocol.Slot
	retire []slotprotocol.Slot
}

// chooseWarmSlot picks a warm slot of the claim's pool, unless take is
// false (a fresh slot: the pool's warm slots are then only evictable). want,
// when set, is the only slot ID the claim may take (a worktree's driver
// slot). held counts
// the profile's slots other items' claims hold. The caller holds the
// repository's slot-assignment lock, and the profile's lock when it has a
// pool limit; the slots to retire are marked as being collected, and the
// caller destroys them once it releases those locks.
func (s *Service) chooseWarmSlot(ctx context.Context, m model.Manifest, profile model.PlacementProfile, backend *placement.Backend, labels map[string]string, want string, held int, take bool) (warmChoice, error) {
	listed, err := backend.List(ctx, s.registry.Owner)
	if err != nil {
		return warmChoice{}, fmt.Errorf("list %s slots: %w", backend.Name(), err)
	}
	items, errs := s.store.ListManifests()
	if len(errs) > 0 {
		return warmChoice{}, errs[0]
	}
	claimed := map[string]bool{}
	for _, item := range items {
		if c := item.Checkout.Claim; c != nil && c.Placement != nil {
			claimed[c.Placement.SlotID] = true
		}
	}
	listed = slices.Clone(listed)
	sort.Slice(listed, func(i, j int) bool { return listed[i].SlotID < listed[j].SlotID })
	repository := repositoryKey(m.Repository)
	var choice warmChoice
	var others []slotprotocol.Slot
	for i := range listed {
		slot := listed[i]
		if slot.SlotID == "" || slot.Labels[slotprotocol.LabelOwner] != s.registry.Owner || slot.Labels[slotprotocol.LabelSlot] != slot.SlotID || slot.Labels[labelProfile] != profile.Name || claimed[slot.SlotID] {
			continue
		}
		if _, busy := collecting.Load(slot.SlotID); busy {
			continue
		}
		switch {
		case slot.Labels[labelSettings] != labels[labelSettings] || retiredEnvironment(slot.Labels[labelEnvironment], labels[labelEnvironment]):
			choice.retire = append(choice.retire, slot)
		case take && choice.chosen == nil && slot.Labels[labelPool] == labels[labelPool] && slot.Labels[slotprotocol.LabelRepository] == repository && (want == "" || slot.SlotID == want):
			choice.chosen = &listed[i]
		default:
			others = append(others, slot)
		}
	}
	// Warm slots count against the pool limit: a claim that makes a new
	// slot evicts warm ones of other pools rather than exceed it.
	if choice.chosen == nil && profile.PoolLimit > 0 {
		excess := held + len(others) + 1 - profile.PoolLimit
		if excess > len(others) {
			return warmChoice{}, poolLimitError(profile)
		}
		if excess > 0 {
			choice.retire = append(choice.retire, others[:excess]...)
		}
	}
	return choice, nil
}

// retireSlots destroys warm slots a claim retired, each marked as being
// collected until its destroy ends. Failures are warnings: the slots stay
// for collection.
func (s *Service) retireSlots(ctx context.Context, backend *placement.Backend, slots []slotprotocol.Slot, done []func()) []string {
	var warnings []string
	for i, slot := range slots {
		if err := backend.Destroy(ctx, slot.Handle); err != nil {
			warnings = append(warnings, fmt.Sprintf("could not destroy warm slot %s: %v; it remains for collection", slot.SlotID, err))
		}
		if i < len(done) {
			done[i]()
		}
	}
	return warnings
}

// rootScript runs a shell script in a slot's root through its driver,
// outside any claim's fence, with bounded output.
func rootScript(ctx context.Context, backend *placement.Backend, handle json.RawMessage, root, script string, args ...string) (int, string, error) {
	var stderr limitedWriter
	stderr.limit = 4 << 10
	code, err := backend.Exec(ctx, handle, slotprotocol.ExecRequest{Argv: append([]string{"/bin/sh", "-c", script, "sh"}, args...), Dir: root, StopProcessGroup: true}, slotprotocol.Stdio{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &stderr})
	return code, strings.TrimSpace(stderr.String()), err
}

// parkScript leaves a released slot for the next claim: wi's files for the
// item removed and the release marker written.
const parkScript = `set -e
rm -rf -- ` + "conversation r c bin " + CloneCheckoutDir + `.partial ` + claimMarker + `
: > ` + releasedMarker

// claimScript takes a parked slot for claim $1: only a slot released
// through its checks, or one this claim already took, is accepted (exit 3
// otherwise). wi's files for the previous claim are removed again, since
// anything in the slot may have written them since.
//
// It first checks that the slot can still be written where wi writes: its
// root, and the clone's checkout and Git directory when there is one (exit
// 4 otherwise). A slot whose filesystem went read-only (a VM's, after the
// host disk filled up) or is full would only fail later, and less clearly.
// The probe is a directory of a name the claim chooses, made and removed:
// mkdir follows no link the previous item may have left.
const claimScript = `set -e
probe=".wi-probe-$1"
for dir in . ` + CloneCheckoutDir + ` ` + CloneCheckoutDir + `/.git; do
	[ "$dir" = . ] || [ -e "$dir" ] || continue
	if [ -L "$dir" ] || [ ! -d "$dir" ]; then
		echo "$dir is not a directory" >&2
		exit 5
	fi
	rm -rf -- "$dir/$probe" 2>/dev/null || true
	if ! failed=$(mkdir -- "$dir/$probe" 2>&1); then
		echo "cannot write in $dir: $failed" >&2
		exit 4
	fi
	rmdir -- "$dir/$probe" || exit 4
done
if [ ! -f ` + releasedMarker + ` ] || [ -L ` + releasedMarker + ` ]; then
	[ -f ` + claimMarker + ` ] && [ ! -L ` + claimMarker + ` ] && [ "$(cat ` + claimMarker + `)" = "$1" ] || exit 3
fi
rm -rf -- ` + "conversation r c bin " + CloneCheckoutDir + `.partial ` + claimMarker + `
printf '%s' "$1" > ` + claimMarker + `
rm -f -- ` + releasedMarker

// takeWarmSlot prepares a reserved warm slot for its new claim: its
// processes ended (the slot is stopped and started again), the slot created again by its ID, which returns it, checked to be
// writable where wi writes, and wi's files for the previous claim removed.
// A slot that fails any of these, or was not released through its checks
// (forced, or left by a crash), is not taken: it is destroyed and the claim
// gets a fresh slot. It returns the created slot, or false and why the
// claim must make a fresh one.
func (s *Service) takeWarmSlot(ctx context.Context, m model.Manifest, backend *placement.Backend, request slotprotocol.CreateRequest) (slotprotocol.Slot, bool, string, error) {
	p := m.Checkout.Claim.Placement
	description, err := backend.Describe(ctx)
	if err != nil {
		return slotprotocol.Slot{}, false, "", err
	}
	drop := func(handle json.RawMessage, reason string, cause error) (slotprotocol.Slot, bool, string, error) {
		return slotprotocol.Slot{}, false, reason, s.dropWarmSlot(ctx, backend, handle, cause)
	}
	// Pinning takes a warm slot only from a driver whose slots are reusable;
	// the driver may have been replaced since.
	if !description.Capabilities.Reusable() {
		return drop(p.Handle, "is no longer reusable: its driver cannot stop it", fmt.Errorf("its driver's slots are not reusable"))
	}
	if len(p.Handle) > 0 {
		if err := backend.Stop(ctx, p.Handle); err != nil {
			return drop(p.Handle, warmReason("could not be stopped", err), fmt.Errorf("stop: %w", err))
		}
	}
	placed, err := backend.Create(ctx, request)
	if err != nil {
		return drop(p.Handle, warmReason("could not be created again", err), fmt.Errorf("create: %w", err))
	}
	if status, err := backend.Status(ctx, placed.Handle); err == nil && status.State == slotprotocol.StateStopped {
		if err := backend.Start(ctx, placed.Handle); err != nil {
			return drop(placed.Handle, warmReason("could not be started", err), fmt.Errorf("start: %w", err))
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	code, stderr, err := rootScript(runCtx, backend, placed.Handle, placed.Root, claimScript, m.Checkout.Claim.ID)
	switch {
	case err != nil:
		return drop(placed.Handle, warmReason("could not run wi's checks", err), err)
	case code == 3:
		return drop(placed.Handle, "was not released through its checks", fmt.Errorf("it was not released through its checks"))
	case code == 4:
		cause := fmt.Errorf("%s", stderr)
		return drop(placed.Handle, warmReason("could not be written", cause), cause)
	case code == 5:
		cause := fmt.Errorf("%s", stderr)
		return drop(placed.Handle, "had a broken checkout ("+stderr+")", cause)
	case code != 0:
		cause := fmt.Errorf("exit %d: %s", code, stderr)
		return drop(placed.Handle, warmReason("failed wi's checks", cause), cause)
	}
	return placed, true, "", nil
}

// warmReason says why a warm slot was not taken, naming a full or
// read-only filesystem when that was the cause.
func warmReason(what string, err error) string {
	switch full, readOnly := storageFailure(err); {
	case readOnly:
		return fmt.Sprintf("had a read-only filesystem (%v)", err)
	case full:
		return fmt.Sprintf("had a full filesystem (%v)", err)
	}
	return fmt.Sprintf("%s (%v)", what, err)
}

// dropWarmSlot destroys a warm slot a claim could not take. Its error is the
// claim's only when the destroy fails too: the claim then cannot proceed
// with a fresh slot of its own in good conscience, as the old one holds the
// same reservation.
func (s *Service) dropWarmSlot(ctx context.Context, backend *placement.Backend, handle json.RawMessage, cause error) error {
	if len(handle) == 0 {
		return nil
	}
	if err := backend.Destroy(ctx, handle); err != nil {
		return fmt.Errorf("the warm slot could not be taken (%v) nor destroyed: %w", cause, err)
	}
	return nil
}

// parkPlacement keeps a released claim's reusable driver slot for the next
// claim: its per-claim files removed, the release marker written, and the
// slot stopped. A slot that cannot be parked is destroyed instead.
func (s *Service) parkPlacement(ctx context.Context, m model.Manifest) ([]string, error) {
	p := m.Checkout.Claim.Placement
	backend, err := s.registry.Driver(p.Driver, p.Config, p.DriverCommand, p.DriverPath)
	if err != nil {
		return nil, err
	}
	if len(p.Handle) == 0 || p.Root == "" {
		return nil, s.destroyPlacement(ctx, m)
	}
	// Pool labels say that the slot was reusable when it was made; its
	// driver may have been replaced since.
	if description, err := backend.Describe(ctx); err != nil || !description.Capabilities.Reusable() {
		return nil, s.destroyPlacement(ctx, m)
	}
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	code, stderr, err := rootScript(runCtx, backend, p.Handle, p.Root, parkScript)
	cancel()
	if err != nil || code != 0 {
		if err == nil {
			err = fmt.Errorf("exit %d: %s", code, stderr)
		}
		warning := fmt.Sprintf("could not keep slot %s for reuse (%v); destroyed it", p.SlotID, err)
		return []string{warning}, s.destroyPlacement(ctx, m)
	}
	var warnings []string
	if err := backend.Stop(ctx, p.Handle); err != nil {
		warnings = append(warnings, fmt.Sprintf("could not stop warm slot %s: %v; the next claim stops it", p.SlotID, err))
	}
	return warnings, nil
}

// WarmSlotProfile names the placement profile a listed driver slot was
// pooled for, or "" for a slot of no pool: one made fresh for one item,
// for a driver whose slots are not reusable, or before slots were pooled.
func WarmSlotProfile(slot slotprotocol.Slot) string {
	if slot.Labels[labelPool] == "" {
		return ""
	}
	return slot.Labels[labelProfile]
}
