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

## Next delivery and later milestones

Still in milestone 3: slot driver protocol and conformance kit, the
`directory` test driver, doctor and collect jobs, setup plugins using slot
`Exec` and `Put`, and the directory-profile end-to-end test. The source is
the boxes spike at `32ea0ab`, renamed without merging that branch.

Later milestones retain clone-mode bundle exchange and quarantine, enforcing
sandboxes, relayed execution, containers and VMs, pooling, remote recovery,
and moving existing items between profiles. No current profile claims
isolation and no setup-plugin redesign is included here.

Protected documentation was not changed. AGENTS.md's access-target list now
omits the new placement-profile kind and needs an explicitly authorized
update. README.md and the wi skill have not been edited.
