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
  `index-pack --strict` into a temporary object directory (as first built,
  a fetch with `transfer.fsckObjects` into `…/incoming`; see hardening
  points 5 and 6); the snapshot must have exactly one parent; only then are
  the objects moved into the store and `…/head`, `…/snapshot` and
  `…/received` set, in one transaction. The item's branch moves by compare-and-swap when the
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
  bundle limit, and a byte budget for accepted exports (hardening point 11).
- Moving an item between placements (milestone 9).

## Hardening before milestone 5

The placements item reviewed milestone 4 before the first hostile slot. Its
points, as fixed or decided:

1. **Work after an export is tracked.** The flaky
   `TestCloneSlotMergesFenceAndRefresh` cleanup failure had two causes: the
   test's slots directory was created after the daemon fixture, so it was
   removed before the daemon closed; and the refreshes that follow an export
   (`afterCloneExport`) ran detached from any request or job. The fixture now
   creates the directory first, and the refreshes run as a tracked daemon
   task (`app.BackgroundTasks`, `App.Background`): the server's Close cancels
   them and waits, after captures and jobs, which can start them. Without a
   task set (an App built directly in tests) they run inline as before.
2. **Bundles stream.** `PlanSlotBundle` decides what to send;
   `WriteSlotBundle` pipes `git bundle create` straight into the exec's
   standard input. A slot that stops reading closes the pipe, so the writer
   never blocks. No bundle is held in the daemon's memory.
3. **Slot Git output is bounded.** `GitOperations` on any slot other than
   the host's counts standard output and error together, discards past
   `MaxSlotGitOutput` (64 MiB), cancels the command and fails it. Writes to
   the two outputs are serialized, as they often share one buffer. Host
   slots are unchanged.
4. **After an export, the export's word.** A clone merge's source is
   `ExportResult.Head`; a workspace commit (through the API or at close)
   reports the exported head. The slot's reported head and branch only detect
   motion, which refuses the operation. In `Import` they decide only whether
   the slot advances or is left behind: `base` moves only to the head the
   store resolved itself. `TestCloneSlotHeadLieReachesNoRef` gives the slot a
   git that reports main's head: captures record the exported head, the
   merge is refused with both branches unchanged, and `head` and `base` stay
   the exported head; honest again, it merges.
5. **Object checks do not depend on the Git version.** Exports no longer
   use `git fetch` from the bundle file. The pack after the bundle's header
   goes to `index-pack --stdin --fix-thin --strict`, whose object checks have
   long applied, whatever a Git release does when fetching from a bundle. In
   addition the store's Git is probed once per executable
   (`CheckExportObjectChecks`): a valid export into a temporary store must be
   accepted, one with a `..` tree entry refused, its objects not left. A
   clone claim requires the probe, and the placement doctor reports it as
   the `export checks` check.
6. **Refused exports leave nothing.** The pack is indexed into a temporary
   object directory inside the store (`objects/wi-incoming-*`), with the
   store's objects as an alternate and `GIT_QUARANTINE_PATH` set, as Git
   quarantines a push. The checks (snapshot present, exactly one parent,
   connected to the store) run there; only then are its packs moved into the
   store, each index after its pack, and the refs set. The directory is
   removed either way. `TestRepeatedRefusedExportsDoNotGrowTheStore` sends
   three 4 MiB refused exports; the hostile bundle cases check the object
   directory is unchanged. Accepted exports still stay in the store; see 11.
7. **A forced close releases an unreachable clone.** When the clone's
   checks or release fail, `wi close --force` (and a forced shelve) goes on:
   `AbandonClone` tries one export, bounded to 30 seconds, so a slot that
   still answers keeps its uncommitted work in the snapshot ref; it clears
   the claim without `dropCloneRefs`, so the last export stays reachable, and
   its warning names that export's head and snapshot (or says it was never
   exported). The slot is left for collection. Unlike a host worktree, a
   forced close therefore also releases a clone that is reachable but dirty;
   its work is kept in the export refs rather than refused.
   `TestCloneForcedCloseOfUnreachableSlot` removes the slot: close refuses,
   forced close succeeds and keeps the refs.
8. **Dropping a claim's refs checks the branch.** `dropCloneRefs` deletes
   them only when the item's branch contains the last exported head, and
   says what it kept otherwise; `releaseClone`'s refusal of a slot that is
   behind remains what makes that true.
9. **Refresh fan-out: kept eager (decision).** An export calls
   `RefreshCloneUpstreams` only when it moved the item's branch (its head
   differs from the previous revision's), not on every settled turn. An
   export moves only the item's own branch, so the slots refreshed are the
   items whose upstream it is; the integration branch moves by merges, and
   after a merge every slot of the repository does need it (merge requests
   are judged against `origin/upstream`). The manifest scan is the same
   listing other daemon loops make. Refreshes skip busy items (their next
   operation imports), run as tracked tasks, and stop at cancellation. Lazy
   refresh would need a durable stale mark and an import at the start of a
   turn, which the agent runtime does not offer to the workspace layer
   today; the import before a merge already covers correctness. Revisit if
   fan-out shows up in practice.
10. **Receive time (fixed).** On accepting an export the daemon writes a tag
    object pointing at the snapshot, whose tagger date is its own clock, at
    `…/received`. `LatestExport`, the observation and `as_of` use it; an
    export recorded before this falls back to the snapshot's committer date.
11. **Export limits: stated difference (decision).** A host review snapshot
    is built by the daemon file by file and can leave out paths with reasons
    (size, count, type). A clone export is built in the slot, which the
    daemon cannot trust to apply limits, and carries the slot's commits as
    well as its work tree; filtering it in the store would mean rewriting
    history the slot owns. So an export takes everything `git add -A` takes,
    bounded by the 512 MiB bundle, refused whole beyond it, and reports only
    attached paths as excluded. Refused exports leave nothing (6). Accepted
    ones are the item's own work and stay, as host revisions do; a per-item
    byte budget for accepted exports is left to milestone 5, where the slot
    is hostile.
12. `afterCloneExport` uses the configured Git (`App.storeGit`).
13. The export script removes its private index in an `EXIT` trap (signals
    exit through it). `TestCloneExportFailureLeavesNoIndex` makes `git add`
    fail on an unreadable file.
14. `nameCommits` documents that `send/0..n` are fixed per claim and safe
    only under the item's operation lock, which every caller holds.
15. The placement doctor of a clone profile runs the helper's new `ping`
    operation in its throwaway slot (`file helper`), so a helper that cannot
    run there fails the profile's check.

### Hostile cases

On the `directory` driver, a slot may hold an executable `hostile-git` at
its root that the test driver runs instead of git for the commands the
daemon runs there as git (`apitest.DirectoryHostileGit`):

- unbounded output (`TestCloneSlotUnboundedGitOutputIsRefused`): refused at
  the bound, usable again once honest;
- a head it did not export (`TestCloneSlotHeadLieReachesNoRef`);
- a large tree exported repeatedly: refused exports at the store level
  (`TestRepeatedRefusedExportsDoNotGrowTheStore`, the oversized-bundle case);
  a 512 MiB export through a slot is not run in the suite;
- an export script failing midway (`TestCloneExportFailureLeavesNoIndex`);
- an unreachable slot (`TestCloneForcedCloseOfUnreachableSlot`).

`apitest.WaitDone` waits for a job without requiring success, for tests of
refusals.

## Protected documentation

Not edited. README.md and the wi skill describe checkouts as host worktrees
and do not mention clone mode; AGENTS.md's model of workspaces ("Managed
slots are reusable wi-owned worktrees") does not cover a clone slot, which is
neither reused nor a worktree. These need an explicitly authorized update.
