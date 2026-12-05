# Placements milestone 4: clone mode without a mirror

A `clone` checkout mode on slot drivers (exercised with the `directory` test
driver). The slot holds its own repository with no remote and shares no files
with the store; wi exchanges commits with it by bundles through the driver's
`exec`. Host and worktree behaviour is unchanged. See
[Slot drivers](../slot-drivers.md#clone-mode) for the user-facing summary.

## What was built

### The clone slot

`cloneSlot` (`internal/app/core/workspace/clone_slot.go`) implements `Slot`
for a claim whose pinned placement has `checkout_mode = clone` on a driver
other than `host`. It wraps the direct slot for `Exec` and `Ensure`; every
other operation states where it runs:

| Reader | How it works for a clone |
| --- | --- |
| Files (list, search, read, save, put, attached copies) | Through the slot: Git listing via `exec`, file access via the helper `wi internal-slot-files` (`internal/slotfiles`), which works under `os.Root` without following links. |
| Uncommitted changes | From the latest export, with `as_of` (new `GetUncommittedChangesResponse.as_of`). Closing plans use a fresh export (`CurrentUncommittedChanges`). |
| Status observation | From the latest export; reported stale ("as of the slot's export at …") rather than absent. |
| Review capture | Exports, then captures the export's snapshot. |
| Commit | Commits in the slot, then exports. |
| Setup and run | Through `Exec`; the setup marker through the helper. |
| Repository files and attachments | `Put`/`Read` through the helper. Attached paths are excluded from exports. |
| Host path | Always empty (see below). |

The checkout is `ROOT/checkout` in the driver's slot. The claim's path is
saved empty while the slot is `creating` and set once the driver returns the
root; the store accepts an empty path only for that state.

### Seed, export and import

`internal/git/slot_exchange.go` holds the store side; the slot side runs as
short shell scripts through `exec`, with `core.hooksPath=/dev/null`,
`gc.auto=0` and `maintenance.auto=false`.

- **Seed** at claim: `git init --template=` into a partial directory, moved
  into place once the item's branch, `origin/self`, `origin/upstream` and
  `origin/INTEGRATION` are unbundled and checked out. The store's
  `info/exclude` is copied. The store ref `refs/wi/slot/ITEM/GEN/base`
  records a finished seed and the store head the slot is known to contain.
- **Export**: a snapshot commit of the work tree built with a private index
  (`git add -A` minus attached paths, honouring the store's excludes), whose
  one parent is the slot's head; a bundle of `refs/wi/export/snapshot`
  against the store's commits the slot has; a size-limited copy into the
  daemon; `bundle list-heads` must name exactly that ref; `bundle verify`;
  a fetch with `transfer.fsckObjects` into `…/incoming`; the snapshot must
  have exactly one parent; only then are `…/head` and `…/snapshot` set, in
  one transaction. The item's branch moves by compare-and-swap when the
  store head equals `base` or is an ancestor of the slot's head.
- **The export fence**: otherwise the branch does not move, the quarantine
  refs keep the export, `origin/self` is refreshed in the slot, and the agent
  is told to rebase onto it (held notice `slot_behind`).
- **Import**: sends what the slot lacks (falling back to a full bundle if its
  have-list is unknown to the store) and updates its remote refs. When the
  item's own branch moved and the slot still holds `base`, the branch
  advances by `update-ref` compare-and-swap, then `read-tree -m -u`, which
  keeps uncommitted edits; on failure the ref is restored and the slot is
  reported behind.
- **Upstream refresh**: after an export moves a branch that other clones use
  as upstream, after a merge into it, on repository sync, before a merge of
  the item, and when a merge request is refused for a conflict (the notice
  then says to rebase onto `origin/upstream`).
- **Merges** in both directions: a clone source is exported (refused if
  behind) and imported after publish; a clone target is exported before the
  merge (refused if behind) and imported after, advancing in place when it
  can (`checkout.updated_by_merge`).

### Review notes

1. **Slot-assignment lock.** Create saves the reservation under the
   repository's lock, releases it, and runs the driver's create and the seed
   outside it. Collection reads the claims again and marks the slot as being
   collected under the lock, then destroys outside it; a claim reserving a
   slot being collected is refused and retried
   (`TestClaimRefusesASlotBeingCollected`, and the existing collection race
   test still passes).
2. **Empty host path.** A claimed checkout with no host path runs host
   processes in `/`: the agent supervisor's working directory
   (`ExecutionCWD`), the tmux session directory (which also omits
   `WI_WORKTREE`). Pane directory checks are skipped. direnv does nothing for
   an empty checkout path. Shell splits find no host root and run at the slot
   root. Each has a test.

### Placement policy

`Registry.Profile` accepts `clone` on non-isolating host-kind drivers with
shared sockets; the mount capability is required only for `worktree`. `clone`
on the built-in `host` driver is refused. Reuse stays `none` for drivers.

## Tests

- `internal/git/slot_exchange_test.go`: hostile bundles, each refused for its
  reason with the store's refs unchanged: an extra ref, the wrong ref, two
  parents, no parent, garbage, truncation, missing prerequisites, an object
  failing fsck (a `..` tree entry), and an oversized bundle. Also atomic ref
  updates, the namespace guard for deletes, and incremental bundles.
- `internal/daemonapi/api_clone_test.go`: readers with no host worktree (no
  remote; listing; read and save; a symlink to a host file not followed;
  changes before and after an export with `as_of`; quarantine refs; hooks and
  config rewritten by the agent not run by the export; commit; release
  removing the slot and its refs), and merges both ways, the fence,
  upstream refresh and in-place advance.
- `cmd/wi/e2e_test.go` `TestCLIDirectoryCloneEndToEnd`: the real binary with
  the fake driver: files, a run command, checkpoint, changes, an agent's merge
  request, the owner's merge, the clone clean after it, and close.
- Collection marking and empty-host-path tests as above.
- Full suite, race tests on touched packages, `go vet ./...`, Buf lint and
  regeneration.

## Decisions

- **Hooks.** wi's exchange never runs the slot's hooks. A commit wi makes in
  the slot (`CommitChanges`, a workspace commit) is an ordinary commit there
  and runs the clone's own hooks inside the slot, where the agent could run
  them anyway.
- **Project trust.** Clone slots are not trusted projects for agents: trust
  needs a registered, managed host path.
- **The daemon's repository environment** is still passed to slot Git
  explicitly, as for direct slots (milestone 3 note); an enclosing driver
  needs it from the slot instead.
- **Setup `PrepareCheckout` hook.** The host-pool preparation hook does not
  run for clones; setup runs through `Exec` like any driver slot.
- **API.** One additive field (`GetUncommittedChangesResponse.as_of`); no new
  procedure, so `access.go` and `procedures.go` are unchanged. The helper is
  an internal command of the `wi` binary, not an API.

## Deferred

- Slot reuse for drivers (milestone 7). The import path already sends only
  what a slot lacks, so a reused clone will receive only what is new.
- Terminals on driver slots; clone agents run headless.
- Enclosing drivers, relayed transports and an in-slot Git environment
  (milestone 5).
- A daemon-side bound on the work tree's size other than the 512 MiB export
  bundle limit.
- Moving an item between placements (milestone 9).

## Protected documentation

Not edited. README.md and the wi skill describe checkouts as host worktrees
and do not mention clone mode; AGENTS.md's model of workspaces ("Managed
slots are reusable wi-owned worktrees") does not cover a clone slot, which is
neither reused nor a worktree. These need an explicitly authorized update.
