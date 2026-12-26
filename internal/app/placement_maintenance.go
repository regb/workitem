package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/creack/pty"
	workspacecore "github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/placement"
	"github.com/regb/workitem/internal/runtimepath"
	"github.com/regb/workitem/internal/slotfiles"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

type PlacementCheck struct {
	Name, Detail string
	OK, Required bool
}
type PlacementCheckResult struct {
	Checks   []PlacementCheck
	OK       bool
	OS, Arch string
}

type placementCheckOutput struct{ buffer *bytes.Buffer }

func (w *placementCheckOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (64 << 10) - w.buffer.Len()
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = w.buffer.Write(p)
	}
	return n, nil
}

const doctorSlotPrefix = "wi-doctor-"
const slotCreatedLabel = "wi.created"

// CheckPlacementProfile pins one profile for its throwaway slot, reports its
// checks, and destroys the slot even if the job is cancelled.
func (a *App) CheckPlacementProfile(ctx context.Context, name string, commands []string, log io.Writer, phase func(string)) (result PlacementCheckResult, err error) {
	result.OK = true
	profiles, err := a.LoadPlacementProfiles(ctx)
	if err != nil {
		return result, err
	}
	profile, ok := profiles.Find(name)
	if !ok {
		return result, fmt.Errorf("placement profile %q not found", name)
	}
	result, err = a.checkPlacementProfile(ctx, profile, commands, log, phase)
	if err == nil {
		if note, ok := a.repositoryFilesNote(ctx, profile, profiles); ok {
			result.Checks = append(result.Checks, note)
			fmt.Fprintf(log, "%s: %t %s\n", note.Name, note.OK, note.Detail)
		}
	}
	return result, err
}

// repositoryFilesNote names the repositories that default to an enclosing
// profile and have repository files: those files, often secrets such as
// .env, are copied into every slot of theirs, and the sandbox's network
// rule decides where they can go from there.
func (a *App) repositoryFilesNote(ctx context.Context, profile model.PlacementProfile, profiles model.PlacementProfiles) (PlacementCheck, bool) {
	_, description, err := a.PlacementRegistry.Profile(ctx, profile)
	if err != nil {
		return PlacementCheck{}, false
	}
	claim := model.WorkspaceClaim{Placement: &model.Placement{Driver: profile.Driver, DriverIsolation: description.Capabilities.Isolation}}
	if !description.Capabilities.Sockets {
		claim.Placement.Transport = model.TransportRelayed
	}
	if !claim.Enclosed() {
		return PlacementCheck{}, false
	}
	names := []string{}
	for repository, name := range profiles.RepositoryDefaults {
		if name != profile.Name {
			continue
		}
		if entries, err := os.ReadDir(a.Store.RepositoryFilesDir(repository)); err == nil && len(entries) > 0 {
			names = append(names, repository)
		}
	}
	if len(names) == 0 {
		return PlacementCheck{}, false
	}
	sort.Strings(names)
	return PlacementCheck{Name: "repository files", OK: true, Required: false, Detail: fmt.Sprintf("repositories %s copy their repository files (often secrets such as .env) into each slot; the sandbox's network rule decides where they can go", strings.Join(names, ", "))}, true
}

func (a *App) checkPlacementProfile(ctx context.Context, profile model.PlacementProfile, commands []string, log io.Writer, phase func(string)) (result PlacementCheckResult, err error) {
	result.OK = true
	phase("validating slot driver")
	backend, description, err := a.PlacementRegistry.Profile(ctx, profile)
	if err != nil {
		return result, err
	}
	if backend.Client != nil && a.RememberPlacementSource != nil {
		if err := a.RememberPlacementSource(ctx, model.PlacementSource{Driver: profile.Driver, Config: backend.Config, Command: backend.Command, Path: a.ownEnvironment()["PATH"]}); err != nil {
			return result, err
		}
	}
	add := func(check PlacementCheck) {
		result.Checks = append(result.Checks, check)
		if check.Required && !check.OK {
			result.OK = false
		}
		fmt.Fprintf(log, "%s: %t %s\n", check.Name, check.OK, check.Detail)
	}
	isolation := description.Capabilities.Isolation
	if isolation == "" || isolation == "none" {
		add(PlacementCheck{Name: "driver", OK: true, Required: true, Detail: description.Name + ": environment, not isolation"})
	} else {
		add(PlacementCheck{Name: "driver", OK: true, Required: true, Detail: fmt.Sprintf("%s: %s isolation", description.Name, isolation)})
	}
	if isolation == "process" {
		// What a sandbox lets its slots run decides how much they reach: say
		// which, so the operator sees it beside the checks.
		mode, _ := profile.Config["executables_default"].(string)
		detail := "system: the system's, package managers' and the daemon's PATH programs (executables_default listed keeps an enumerated set, for untrusted work)"
		if mode == "listed" {
			detail = "listed: the shells, Git, base tools and the profile's executables only"
		}
		add(PlacementCheck{Name: "executables", OK: true, Required: false, Detail: detail})
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return result, err
	}
	phase("creating throwaway slot")
	slot, err := backend.Create(ctx, slotprotocol.CreateRequest{SlotID: doctorSlotPrefix + hex.EncodeToString(nonce[:]), Owner: a.PlacementRegistry.Owner, Labels: map[string]string{slotCreatedLabel: strconv.FormatInt(time.Now().Unix(), 10)}})
	if err != nil {
		return result, err
	}
	defer func() {
		phase("destroying throwaway slot")
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if cleanupErr := backend.Destroy(cleanup, slot.Handle); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("destroy doctor slot %s: %w", slot.SlotID, cleanupErr))
		}
	}()
	result.OS, result.Arch = slot.Platform.OS, slot.Platform.Arch
	add(PlacementCheck{Name: "create", OK: true, Required: true, Detail: slot.Platform.OS + "/" + slot.Platform.Arch})
	phase("checking slot commands")
	run := func(argv []string) (string, error) {
		var out bytes.Buffer
		code, err := backend.Exec(ctx, slot.Handle, slotprotocol.ExecRequest{Argv: argv, Dir: slot.Root, StopProcessGroup: true}, slotprotocol.Stdio{Stdout: &placementCheckOutput{buffer: &out}, Stderr: log})
		if err == nil && code != 0 {
			err = fmt.Errorf("exit status %d", code)
		}
		return strings.TrimSpace(out.String()), err
	}
	for _, check := range append([]string{"sh", "git"}, commands...) {
		out, runErr := run([]string{"sh", "-c", `command -v "$1"`, "sh", check})
		detail := out
		if runErr != nil {
			detail = runErr.Error()
		}
		add(PlacementCheck{Name: check, OK: runErr == nil && out != "", Required: true, Detail: detail})
	}
	out, runErr := run([]string{"sh", "-c", `printf slot-check > check && cat check && rm check`})
	detail := out
	if runErr != nil {
		detail = runErr.Error()
	}
	add(PlacementCheck{Name: "files", OK: runErr == nil && out == "slot-check", Required: true, Detail: detail})
	if isolation != "" && isolation != "none" && a.DataRoot != "" {
		// What an isolating slot must not reach: wi's data root and the
		// operator's credential in it, and the user's home directory.
		phase("checking isolation")
		secret := credential.OperatorFile(a.DataRoot)
		home := a.ownEnvironment()["HOME"]
		if home == "" || home == "/" {
			home = a.DataRoot
		}
		// A slot may have a directory of the same path that holds nothing of
		// the host's: a marker in the host's tells them apart, and a write is
		// looked for on the host.
		marker := ".wi-isolation-check-" + hex.EncodeToString(nonce[:])
		written := filepath.Join(a.DataRoot, marker+"-write")
		defer os.Remove(written)
		for _, dir := range []string{a.DataRoot, home} {
			path := filepath.Join(dir, marker)
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				fmt.Fprintf(log, "isolation check: %v\n", err)
			}
			defer os.Remove(path)
		}
		out, runErr := run([]string{"sh", "-c", `for dir in "$1" "$3"; do case "$(ls -A "$dir" 2>/dev/null)" in *"$4"*) echo "$dir";; esac; done; if cat "$2" >/dev/null 2>&1; then echo "$2"; fi; (: > "$1/$4-write") 2>/dev/null; true`, "sh", a.DataRoot, secret, home, marker})
		if _, err := os.Lstat(written); err == nil {
			out = strings.TrimSpace(out + "\n" + a.DataRoot + " (write)")
		}
		detail := "the data root, the operator credential and the home directory are out of reach"
		if runErr != nil {
			detail = runErr.Error()
		} else if out != "" {
			detail = "the slot reached " + strings.ReplaceAll(out, "\n", ", ")
		}
		add(PlacementCheck{Name: "isolation", OK: runErr == nil && out == "", Required: true, Detail: detail})
	}
	// A relayed slot's terminal agents are reached through its slot agent,
	// not through sockets this check could open.
	if isolation != "" && isolation != "none" && description.Capabilities.Sockets && filepath.IsAbs(strings.TrimSpace(a.SelfPath)) {
		phase("checking terminal agents")
		add(a.checkTerminalAgents(ctx, func(ctx context.Context, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
			request.Dir = slot.Root
			return backend.Exec(ctx, slot.Handle, request, stdio)
		}))
	}
	if profile.CheckoutMode == "clone" {
		// A clone's files are reached through wi's helper running in the
		// slot, and its exports rely on the store's Git checking objects.
		phase("checking clone mode")
		helper := a.cloneOptions().Helper
		// An enclosing slot runs the helper only when granted, as a claim's
		// slot does.
		var grants []slotprotocol.Grant
		if !description.Capabilities.Sockets {
			// A relayed slot runs its own copy of wi, of its platform.
			binary, uploadErr := a.ensureSlotBinary(ctx, throwawaySlot{backend: backend, slot: slot}, &model.Placement{SlotID: slot.SlotID, Root: slot.Root, OS: slot.Platform.OS, Arch: slot.Platform.Arch})
			if uploadErr != nil {
				helper = nil
				add(PlacementCheck{Name: "wi in the slot", OK: false, Required: true, Detail: uploadErr.Error()})
			} else {
				helper = []string{binary}
			}
		} else if len(helper) > 0 && filepath.IsAbs(helper[0]) {
			grants = append(grants, slotprotocol.Grant{Path: filepath.Clean(helper[0]), Access: slotprotocol.GrantExecute})
		}
		files := slotfiles.Client{Helper: helper, Exec: func(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (int, error) {
			return backend.Exec(ctx, slot.Handle, slotprotocol.ExecRequest{Argv: argv, Dir: slot.Root, StopProcessGroup: true, Grants: grants}, slotprotocol.Stdio{Stdin: stdin, Stdout: stdout, Stderr: &placementCheckOutput{buffer: &bytes.Buffer{}}})
		}}
		detail := strings.Join(helper, " ")
		pingErr := files.Ping(ctx)
		if pingErr != nil {
			detail = fmt.Sprintf("%s cannot run in the slot: %v", detail, pingErr)
		}
		add(PlacementCheck{Name: "file helper", OK: pingErr == nil, Required: true, Detail: detail})
		detail = "objects of slot exports are checked"
		probeErr := a.storeGit().CheckExportObjectChecks(ctx)
		if probeErr != nil {
			detail = probeErr.Error()
		}
		add(PlacementCheck{Name: "export checks", OK: probeErr == nil, Required: true, Detail: detail})
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	return result, nil
}

// throwawaySlot runs the doctor's commands in its throwaway slot.
type throwawaySlot struct {
	backend *placement.Backend
	slot    slotprotocol.Slot
}

func (s throwawaySlot) Exec(ctx context.Context, req workspacecore.ExecRequest) (int, error) {
	env := map[string]string{}
	for _, entry := range req.Environment {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	return s.backend.Exec(ctx, s.slot.Handle, slotprotocol.ExecRequest{Argv: req.Argv, Env: env, Dir: s.slot.Root, StopProcessGroup: req.StopProcessGroup}, slotprotocol.Stdio{Stdin: req.Stdin, Stdout: req.Stdout, Stderr: req.Stderr})
}

// CollectOptions say which slots collection destroys. With no profile, the
// orphans: slots no claim names and no pool keeps warm. With a profile, that
// profile's warm slots, only of one repository when RepositoryID is set:
// how to start a profile from nothing. The built-in local profile's warm
// slots are the host worktrees no claim holds.
type CollectOptions struct {
	Profile      string
	RepositoryID string
}

// CollectPlacementSlots lists resources before the authoritative claim read.
// Reservations are saved before create, so an in-flight create cannot become
// a collection candidate. Sources survive forced release and profile deletion.
// A warm slot is one pooled for a profile that still exists; it is kept
// unless its profile is named.
func (a *App) CollectPlacementSlots(ctx context.Context, collect CollectOptions, log io.Writer, phase func(string)) ([]string, []string, error) {
	if collect.Profile == model.ExecutorLocal {
		return a.collectWarmWorktrees(ctx, collect.RepositoryID, log, phase)
	}
	registry := a.PlacementRegistry
	sources, err := a.LoadPlacementSources(ctx)
	if err != nil {
		return nil, nil, err
	}
	profiles, err := a.LoadPlacementProfiles(ctx)
	if err != nil {
		return nil, nil, err
	}
	type bound struct {
		key     string
		backend *placement.Backend
	}
	boundSources := map[string]bound{}
	add := func(driver string, config json.RawMessage, command []string, path string) error {
		backend, err := registry.Driver(driver, config, command, path)
		if err != nil {
			return err
		}
		raw, _ := json.Marshal(model.PlacementSource{Driver: driver, Config: backend.Config, Command: backend.Command, Path: path})
		key := string(raw)
		boundSources[key] = bound{key: key, backend: backend}
		return nil
	}
	// A source that can no longer be invoked, such as a driver removed from
	// the configuration, is reported and skipped: its slots are left alone.
	destroyed, warnings := []string{}, []string{}
	if err := add("host", nil, nil, ""); err != nil {
		return nil, nil, err
	}
	for _, source := range sources {
		if err := add(source.Driver, source.Config, source.Command, source.Path); err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped a remembered %s driver source: %v", source.Driver, err))
		}
	}
	for _, profile := range profiles.Profiles {
		raw, _ := json.Marshal(profile.Config)
		if err := add(profile.Driver, raw, nil, ""); err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped profile %s: %v", profile.Name, err))
		}
	}
	if collect.Profile != "" {
		if _, ok := profiles.Find(collect.Profile); !ok {
			return nil, nil, fmt.Errorf("placement profile %q not found", collect.Profile)
		}
	}
	// keep reports a listed slot this collection leaves: with a profile,
	// every slot but that profile's warm ones (of the repository, when
	// named); without, the warm slots of every profile that still exists.
	keep := func(slot slotprotocol.Slot) bool {
		pool := workspacecore.WarmSlotProfile(slot)
		if collect.Profile != "" {
			return pool != collect.Profile || collect.RepositoryID != "" && slot.Labels[slotprotocol.LabelRepository] != collect.RepositoryID
		}
		_, exists := profiles.Find(pool)
		return pool != "" && exists
	}
	keys := make([]string, 0, len(boundSources))
	for key := range boundSources {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	type candidate struct {
		slot   slotprotocol.Slot
		source bound
	}
	candidates := []candidate{}
	phase("listing slot drivers")
	for _, key := range keys {
		src := boundSources[key]
		slots, err := src.backend.List(ctx, registry.Owner)
		if err != nil {
			if ctx.Err() != nil {
				return nil, warnings, ctx.Err()
			}
			warnings = append(warnings, fmt.Sprintf("could not list %s slots: %v", src.backend.Name(), err))
			continue
		}
		for _, slot := range slots {
			if slot.SlotID == "" || slot.Labels[slotprotocol.LabelOwner] != registry.Owner || slot.Labels[slotprotocol.LabelSlot] != slot.SlotID {
				continue
			}
			if keep(slot) {
				continue
			}
			if strings.HasPrefix(slot.SlotID, doctorSlotPrefix) {
				created, e := strconv.ParseInt(slot.Labels[slotCreatedLabel], 10, 64)
				if e != nil || time.Since(time.Unix(created, 0)) < time.Hour {
					continue
				}
			}
			candidates = append(candidates, candidate{slot: slot, source: src})
		}
	}
	phase("reading live claims")
	known, err := a.claimedSlotIDs()
	if err != nil {
		return nil, warnings, err
	}
	seen := map[string]bool{}
	if collect.Profile != "" {
		phase("destroying warm slots of " + collect.Profile)
	} else {
		phase("destroying orphan slots")
	}
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return destroyed, warnings, err
		}
		key := candidate.slot.Root + "\x00" + candidate.slot.SlotID
		if known[candidate.slot.SlotID] || seen[key] {
			continue
		}
		seen[key] = true
		ok, err := a.destroyOrphanSlot(ctx, candidate.source.backend, candidate.slot)
		if err != nil {
			if errors.Is(err, errClaimsUnreadable) {
				return destroyed, warnings, err
			}
			warnings = append(warnings, fmt.Sprintf("destroy %s: %v", candidate.slot.SlotID, err))
			continue
		}
		if !ok {
			continue
		}
		fmt.Fprintf(log, "destroyed %s\n", candidate.slot.SlotID)
		destroyed = append(destroyed, candidate.slot.SlotID)
	}
	return destroyed, warnings, nil
}

// collectWarmWorktrees destroys the host worktree slots no claim holds, of
// one repository or of every repository with slots.
func (a *App) collectWarmWorktrees(ctx context.Context, repositoryID string, log io.Writer, phase func(string)) ([]string, []string, error) {
	keys := []string{repositoryID}
	if repositoryID == "" {
		entries, err := os.ReadDir(a.Store.WorktreesDir())
		if err != nil && !os.IsNotExist(err) {
			return nil, nil, err
		}
		keys = keys[:0]
		for _, entry := range entries {
			if entry.IsDir() {
				keys = append(keys, entry.Name())
			}
		}
	}
	dataRoot := filepath.Dir(a.Store.WorktreesDir())
	destroyed, warnings := []string{}, []string{}
	phase("destroying warm worktree slots")
	for _, key := range keys {
		root, err := model.OwnedRepositoryGitDir(dataRoot, key)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped worktree slots of %s: %v", key, err))
			continue
		}
		paths, skipped, err := a.workspaceService().DestroyWarmWorktrees(ctx, key, root)
		warnings = append(warnings, skipped...)
		for _, path := range paths {
			name := key + "/" + filepath.Base(path)
			fmt.Fprintf(log, "destroyed %s\n", name)
			destroyed = append(destroyed, name)
		}
		if err != nil {
			return destroyed, warnings, err
		}
	}
	return destroyed, warnings, nil
}

var errClaimsUnreadable = errors.New("cannot read every claim; no slot collected")

// claimedSlotIDs reads every claim's slot ID. Slot identity is
// installation-wide: never collect an ID a claim names, even if a profile was
// edited or a driver reported conflicting metadata.
func (a *App) claimedSlotIDs() (map[string]bool, error) {
	manifests, errs := a.Store.ListManifests()
	if len(errs) > 0 {
		return nil, fmt.Errorf("%w: %w", errClaimsUnreadable, errors.Join(errs...))
	}
	known := map[string]bool{}
	for _, m := range manifests {
		if c := m.Checkout.Claim; c != nil && c.Placement != nil {
			known[c.Placement.SlotID] = true
		}
	}
	return known, nil
}

// destroyOrphanSlot destroys a listed slot unless a claim reserved its ID
// since the slot was listed. Reuse makes slot IDs deterministic, and create
// returns an existing slot for its ID, so a claim reserving the ID of an
// orphan left by a forced close takes that orphan over. Claims reserve under
// the repository's slot-assignment lock; reading the claims again and
// marking the slot under it keeps a new reservation from being destroyed. A
// slot that does not name its repository holds back every repository.
func (a *App) destroyOrphanSlot(ctx context.Context, backend *placement.Backend, slot slotprotocol.Slot) (bool, error) {
	unlock := workspacecore.LockSlotAssignment(slot.Labels[slotprotocol.LabelRepository])
	known, err := a.claimedSlotIDs()
	if err != nil {
		unlock()
		return false, err
	}
	if known[slot.SlotID] {
		unlock()
		return false, nil
	}
	// Marked under the lock, destroyed outside it: a slow or unreachable
	// destroy does not hold back every claim in the repository. A claim
	// reserving this ID meanwhile is refused until the destroy ends.
	done := workspacecore.BeginCollect(slot.SlotID)
	unlock()
	defer done()
	return true, backend.Destroy(ctx, slot.Handle)
}

// checkTerminalAgents does in a slot what a TUI agent's start does: it runs
// the agent's private tmux in a pseudo-terminal, and in its pane wi's own
// executable, which opens a runtime log granted as a file, as drivers do.
// A slot that fails runs its agents headless only: the check warns, it does
// not refuse the profile (terminals may be off on purpose).
func (a *App) checkTerminalAgents(ctx context.Context, exec func(context.Context, slotprotocol.ExecRequest, slotprotocol.Stdio) (int, error)) PlacementCheck {
	check := PlacementCheck{Name: "terminal agents", Required: false}
	fail := func(detail string) PlacementCheck {
		check.Detail = detail + "; TUI agents cannot start in this slot, run them headless"
		return check
	}
	self := filepath.Clean(strings.TrimSpace(a.SelfPath))
	dir, err := os.MkdirTemp("/tmp", "wi-doctor-")
	if err != nil {
		return fail(err.Error())
	}
	defer os.RemoveAll(dir)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	socket, logPath := filepath.Join(dir, "tmux.sock"), filepath.Join(dir, "runtime.log")
	master, terminal, err := pty.Open()
	if err != nil {
		return fail("no pseudo-terminal: " + err.Error())
	}
	defer master.Close()
	defer terminal.Close()
	_ = pty.Setsize(master, &pty.Winsize{Rows: 24, Cols: 80})
	var screen bytes.Buffer
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		_, _ = io.Copy(&placementCheckOutput{buffer: &screen}, master)
	}()
	grants := []slotprotocol.Grant{
		{Path: dir, Access: slotprotocol.GrantListen},
		{Path: logPath, Access: slotprotocol.GrantWrite},
		{Path: self, Access: slotprotocol.GrantExecute},
	}
	tmux := []string{"tmux", "-S", socket, "-f", "/dev/null"}
	run, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	code, err := exec(run, slotprotocol.ExecRequest{
		Argv:      append(append([]string(nil), tmux...), "new-session", "--", self, runtimepath.CheckCommand, logPath),
		Env:       map[string]string{"TERM": "xterm-256color"},
		Grants:    grants,
		Terminals: true,
		TTY:       true,
	}, slotprotocol.Stdio{Stdin: terminal, Stdout: terminal, Stderr: terminal})
	stop, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stopCancel()
	_, _ = exec(stop, slotprotocol.ExecRequest{Argv: append(append([]string(nil), tmux...), "kill-server"), Grants: grants, Terminals: true}, slotprotocol.Stdio{Stdout: io.Discard, Stderr: io.Discard})
	terminal.Close()
	master.Close()
	<-drained
	written, _ := os.ReadFile(logPath)
	switch {
	case err != nil:
		return fail(err.Error())
	case strings.Contains(string(written), runtimepath.CheckLine):
		check.OK, check.Detail = true, "a private tmux runs in a terminal and its pane opens a granted runtime log"
		return check
	case code != 0:
		return fail(fmt.Sprintf("the private tmux exited with status %d: %s", code, lastLine(screen.String())))
	default:
		return fail("the pane could not open a granted runtime log: " + lastLine(screen.String()))
	}
}

// lastLine is the last non-empty line of a terminal's output, its control
// sequences dropped.
func lastLine(screen string) string {
	screen = terminalSequence.ReplaceAllString(screen, "")
	lines := strings.FieldsFunc(screen, func(r rune) bool { return r == '\n' || r == '\r' })
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" && line != "[exited]" && line != "[terminated]" {
			return line
		}
	}
	return "no output"
}

var terminalSequence = regexp.MustCompile(`\x1b(\[[0-9;?>=]*[a-zA-Z]|\][^\x07\x1b]*(\x07|\x1b\\)|[()][0-9A-B]|[=>])`)
