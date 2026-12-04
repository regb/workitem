# Slot contract and path consumers

`workspace.Slot` describes access to a checkout, not a host Git worktree.
Its operations fall into six groups:

- Identity: `Path` is the checkout root inside the slot. `HostPath` is the
  corresponding host path, or empty when there is none.
- Files: listing, reading, saving, searching, attachment-copy comparison and
  removal, and repository-file preparation. These methods do not require the
  caller to open a host path.
- Status: `Status` and the combined HEAD/branch/status `Snapshot` observation.
- Commands: `Exec`. `workspace.GitOperations(slot)` implements checkout Git
  commands, including checkpoint commits, through this method. Git's output
  parsing, flags, review limits, and environment filtering remain in the Git
  adapter. Operation-marker checks execute inside the slot too.
- Exchange: `Export`, `Import`, and `CaptureReviewSnapshot`. Snapshot capture
  still needs an implementation that can create private objects in the shared
  repository store. It is not just a command against an arbitrary checkout.
- Lifecycle: presence checks and setup-claim markers.

Mutations require the item's resource-operation lock. Host `Exec` checks the
captured claim before each process starts. Git helpers therefore check that
fence too, including during multi-command operations. `Exec` cannot hold the
item lock across a process because that process may call `wi` itself.

## Path classification outside workspace core

| Consumer | Path kind | Reason |
| --- | --- | --- |
| `app.RunCommand` | `Path` | `WI_WORKTREE` for the executed command. The working directory is supplied by `Exec`, not by a host path. |
| Workspace setup logs | `Path` | Reports the checkout where setup executes. |
| Workspace setup environment and slot-name derivatives | `Path` | `WI_WORKTREE`, `WI_SLOT`, and the setup request's slot name describe the execution location. |
| Workspace setup plugin subject | `HostPath` | `CheckoutPath` and `BoundaryPath` retain the existing host-path plugin contract. |
| Agent checkout identity and snapshots | `HostPath` | Host runtime startup, terminal working directories, and presentation. |
| Merge result source path | `HostPath` | Result presentation, not Git execution. |
| Start-refresh checkout comparison | `HostPath` | Host `os.Stat`/`os.SameFile` comparison with a host worktree reported by Git. |
| Observer checkout key | `Path` | Matches an inspection to checkout identity, without opening host files. |
| Observer rendered checkout path | `HostPath` | Host-path presentation. An empty host path does not prevent status inspection. |
| Note HEAD capture | Neither | Reads through the observation slot, without requiring either path. |
| Daemon API checkout rendering | `HostPath` | Host-path presentation, also available when the checkout cannot be inspected. |

`TestWorkspaceClaimPathBoundary` records the reviewed `Path` uses outside
workspace core by function and count. A new use must be classified; host
consumers should use `HostPath` instead of adding an exception. The same test
continues to reject direct operational reads of `WorkspaceClaim.Path` and
checkout-only Git adapter calls from the app layer.

The plugin subject contract is unchanged here. Supporting plugins without a
host checkout is separate work. This change also does not add non-host agent
startup or replace start-refresh's host-worktree comparison.
