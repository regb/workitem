# Slot contract and path consumers

`workspace.Slot` (`internal/app/core/workspace/slot.go`) describes access to
a checkout, not a host Git worktree. Three implementations exist: the host
slot, the direct slot (a driver running commands in the shared host
worktree) and the clone slot (the checkout lives in the driver's slot; see
[Slot drivers](../slot-drivers.md#clone-mode)). Its operations fall into six
groups:

- Identity: `Path` is the checkout root inside the slot. `HostPath` is the
  corresponding host path, or empty when there is none (a clone). `Kind` and
  `Isolation` come from the claim's pinned placement.
- Files: `Put`, listing, reading, saving, searching, attachment-copy
  comparison and removal, and repository-file copying. Callers never open a
  host path; a clone serves them through the `wi internal-slot-files`
  helper, which works under `os.Root` without following links.
- Status: `Status` and the combined HEAD/branch/status `Snapshot`. A clone
  answers from its latest export and reports that export's time.
- Commands: `Exec`. `workspace.GitOperations(slot)` implements checkout Git
  commands, including checkpoint commits, through it; output parsing, flags,
  review limits and environment filtering stay in the Git adapter. On slots
  other than the host's, output is bounded and a `-C` directory other than
  the slot root is refused.
- Exchange: `Export`, `Import` and `CaptureReviewSnapshot`. In worktree mode
  export and import only check the claim fence; a clone transfers bundles,
  and its review capture exports and then captures the export's snapshot.
- Lifecycle: `Ensure` and the setup-claim marker.

`Slots.Slot` takes the claim from the caller's resolved manifest and refuses
an absent claim. Mutations require the item's resource-operation lock and
check the claim's ID and generation before acting. `Exec` checks the
captured claim before each process starts, so Git helpers check that fence
during multi-command operations too. `Exec` cannot hold the item lock across
a process, because that process may call `wi` itself. With an allocated
terminal, stdin must be an `io.ReadCloser` whose `Close` unblocks `Read`:
`Exec` closes and joins its input copy when the process ends.

## Path classification outside workspace core

`Path` is what processes in the slot see; `HostPath` is for host consumers,
which must tolerate an empty one.

| Consumer | Path kind | Reason |
| --- | --- | --- |
| `app.RunCommand` | `Path` | `WI_WORKTREE` for the executed command. `Exec` supplies the working directory. |
| Workspace setup log, environment and slot-name derivatives | `Path` | `WI_WORKTREE`, `WI_SLOT` and the setup request's slot name describe where setup executes. |
| Workspace setup plugin subject | `HostPath` | `CheckoutPath` and `BoundaryPath` are host paths: direnv reads host files. For an empty one, in a slot that encloses its processes, it runs the slot's direnv through the request's `Exec`. |
| Agent working directory, conversation directory and checkout snapshot | `Path` | The checkout as the agent sees it. |
| Tmux sessions, pane checks, the supervising `wi agent exec`, direnv | `HostPath` | Host processes; with no host path they run in `/` and pane checks are skipped. |
| Project trust | `Path` | Pre-approval applies to host worktree slots, where both paths are equal; enclosed slots are trusted without it. |
| Merge source | `Path` | The checkout where the merge's Git checks run. |
| Start-refresh checkout comparison | `HostPath` | Host stat against Git's worktree list. |
| Repository-file sync | `HostPath` | Host worktrees holding repository files. |
| Terminal shell | `HostPath` | A tmux pane's host directory relative to the checkout. |
| Observer checkout key | `Path` | Matches an inspection to checkout identity, without opening host files. |
| Observer projected checkout | `HostPath` | Matched against host observations. |
| Daemon API checkout | both | `path` is the checkout as the agent sees it, `host_path` the host's; neither touches checkout files. |

`TestWorkspaceClaimPathBoundary` (`internal/app/slot_boundary_test.go`)
records the reviewed `Path` and `HostPath` uses outside workspace core by
function and count. A new use must be classified. The test loads production
packages with type information, so it also rejects direct operational reads
of `WorkspaceClaim.Path` (through pointers, aliases and promoted fields;
only record storage in `internal/model/manifest.go` and
`internal/store/store.go` is exempt) and checkout-only Git adapter calls
from the app layer.
