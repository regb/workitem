# Placements milestone 3

## First delivery: records and policy

Placement profiles are coordinator records with a revision fence. `local` is
built in and immutable. This delivery accepts only the `host` driver, with
`worktree`, `isolation = none`, and `reuse = slot`. Named host profiles are
useful for exercising selection and permissions without changing local
execution. Other drivers and modes are refused rather than accepted and
silently run on the host.

```
wi placement drivers
wi placement profile add development --driver host
wi placement profile list
wi placement default development --repo REPOSITORY
wi new --place development --title 'Work'
wi start ITEM --place development
wi access grant --item ITEM --on-placement-profile development --level write
```

`put` replaces a complete profile. `remove` refuses `local` and repository
defaults. An empty profile argument to `wi placement default '' --repo REPO`
clears the repository default. Profile mutations and repository-default
changes share one revision in the placement projection.

Selection is explicit choice, then the creating agent's own profile for a
delegation, then repository default, then `local`. Creation records the
selected name. Claiming pins the profile settings, host driver identity,
platform, isolation, checkout mode, reuse, daemon PATH, and slot ID. Existing
claims keep their settings if their profile is edited or deleted. A deleted
profile cannot make a new claim. Legacy local claims remain readable without
a migration. `WorkspaceClaim.path` is the in-slot path; `host_path` is the
host identity. They are equal for the host implementation.

`--place` on start is accepted only before the first claim. Moving an item
that previously held a claim, including a shelved item, is milestone 9.

Placement profiles have a separate access target, `placement_profile`, not
the existing agent `profile`. Listing filters by view, choosing a profile
requires write, and changing or removing one requires manage. Creating one
requires installation administration. Agents hold write on their own pinned
profile. Repository-default changes require repository administration.
Profile use is checked again before claiming a workspace.

Isolation compares declared levels in the order `none`, `process`,
`container`, `vm`. Unknown values fail closed. Shared worktrees and reusable
slots cannot claim isolation. Tests seed synthetic future-driver records to
exercise equal, stronger and weaker isolation, without claiming that the
host implementation provides containment.

## Checks for the first delivery

- Full Go suite, including CLI subprocess and fake-agent end-to-end tests.
- Profile API tests for defaults, explicit choice, delegation, grants,
  isolation, revision fencing, pinned settings, deletion, and real runtime
  startup through the fake agent driver.
- Coordinator tests for concurrent revision fencing, reopening the database,
  malformed projection records, and protected defaults.
- CLI tests for selection, profile mutation, default selection and access
  target syntax.
- `go vet ./...`, API regeneration and Buf lint, private executable build,
  and profile CLI smoke checks inside `wi-smoke`.

The first full run caught a host-only trust check comparing the executor
name with `local`. It now checks the pinned host placement and retains the
registered-store and managed-slot path verification.

## Second delivery: drivers and setup

The slot driver protocol, executable client, conformance kit and directory
test driver were taken from the boxes spike at `32ea0ab`, renamed without
merging that branch. Protocol version 2 rejects box peers and adds declared
kind, isolation, sockets and optional status address. Host and directory run
the same conformance kit. The directory profile exercises the existing host
worktree pool but routes command and agent execution through its pinned driver.

Doctor and collect are durable daemon jobs. Doctor is profile-write scoped;
its progress, results and cancellation follow profile access. Collection is
installation-admin scoped. Remembered driver sources survive profile deletion
and forced release, so they remain discoverable. Collection lists resources
before it reads claims and preserves creating reservations and current doctor
slots. Forced close can report an unreachable driver resource and leave it
for collection, but never treats dirty work as releasable.

Setup and files plugins now use slot `Exec` and `Put`, with no host checkout
fallback. `WI_FILES` is staged inside the slot, excluded before upload and
cleaned after setup. `Put` is claim-fenced and uses rooted, no-follow file
operations and atomic replacement. Repository configuration and source files
remain host-owned inputs. This is not the separate plugin redesign.

The real-binary directory-profile test covers create, headless fake-agent
startup, command execution, file changes, revision capture, an agent's merge
request, owner merge, and close. API tests also cover interrupted create,
claim preservation during collection, deleted-profile discovery, maintenance
job access and forced-close recovery. Existing local TUI and headless tests
remain in the full suite.

The direct implementation accepts only host kind, isolation none, worktree
mode and mounted paths/sockets. Directory terminal allocation is unsupported;
its agent test is headless. Source discovery is bounded and is not a pool.
See [Slot drivers](../slot-drivers.md) for the protocol, configuration and
maintenance behavior.

Later milestones retain clone-mode bundle exchange and quarantine, enforcing
sandboxes, relayed execution, containers and VMs, pooling, remote recovery,
and moving existing items between profiles. No current profile claims
isolation.

Protected documentation was not changed. AGENTS.md's access-target list now
omits the new placement-profile kind and needs an explicitly authorized
update. README.md and the wi skill have not been edited.

## Review of both deliveries

Reviewed against the design before merging. Fixed:

- A close whose slot destroy failed left the claim in `destroying`, and the
  forced close meant to recover it then failed: removing attached copies runs
  Git through the slot, which refuses commands once destroying. A destroying
  claim now skips that step; release checks the host worktree again and
  retries only the destroy. (`TestDirectoryForcedCloseLeavesOrphanForCollection`
  failed on the unreviewed commit.)
- Collection stopped at the first remembered source that could no longer run
  or list. It now skips such a source with a warning and leaves its slots.
- The end-to-end test did not show that processes went through the driver,
  the agent edited nothing, and it closed with `--force`. The directory test
  driver now logs every exec, the fake agent writes the file its prompt
  names, and the item closes normally. Its doc comment had displaced another
  test's; that pre-existing misplacement is fixed too.
- The conformance kit now checks that a driver refuses another protocol
  version and stops descendants for `stop_process_group`.
- The `--driver` help said the default was `local`; it is `host`. A proto
  comment carried a literal `\x27`.

Left as they are, for later milestones or a decision:

- `pass_environment` is validated and pinned but not applied: host-kind slots
  inherit the daemon's environment anyway. It matters from the first
  enclosing driver (milestone 5).
- The built-in `host` driver reuses the `directory` package's implementation
  for doctor and the conformance kit; host claims never call it. If the
  directory driver should stay test-only, the shared code belongs under
  `host`.
- Setup stages `WI_FILES` in a `.wi-setup-files-*` directory inside the
  checkout, excluded through the store's `info/exclude`. A clone-mode slot
  has no such shared exclude; the slot root the driver reports is the better
  home then (milestone 4).
- `wi start --place` writes the manifest from the API handler, under the item
  lock and after the revision check, rather than through a use case.
