# Slot drivers

A placement profile selects a driver and settings for future claims. `local`
is the immutable profile over the built-in `host` driver. Other drivers are
trusted operator executables registered in the installation configuration:

```toml
[slot_drivers.directory]
command = ["/absolute/path/to/directory"]
```

`directory` is a test driver, built with
`go build -o /tmp/directory ./internal/apitest/directory`. It isolates nothing.
Its settings are `dir`, an absolute directory holding per-slot metadata and
scratch roots. The managed Git worktree stays in wi's existing worktree pool.
Commands run through the driver in that shared worktree.

```
wi placement drivers
wi placement profile add development --driver directory --set dir=/tmp/wi-slots
wi placement doctor development --command go
wi placement collect
wi new --place development --title 'Test the environment' --start --agent-mode headless
```

Accepted so far: `host` kinds with isolation `none`, mounted host paths and
shared Unix sockets, and the built-in process sandboxes (below). Checkout
mode `worktree` mounts the shared worktree; checkout mode `clone` (see below)
needs no mount and is refused on the built-in `host` driver. Only the host
worktree is reused: the built-in host profile requires `slot`, and other
drivers require `none`, their default, since their slot is destroyed at
every release until slot reuse is implemented. A profile cannot claim more
isolation than its driver describes, and a shared worktree claims none
whatever the driver. `pass_environment` is validated and pinned; it is
applied to enclosing slots (the sandboxes), and otherwise a process in a
driver slot receives only the variables wi sets for it. Terminals are
refused on non-enclosing driver slots, so their agents run headless.
Relayed transports and prepared images belong to later milestones. The
directory driver does not allocate a terminal.

## Clone mode

A `clone` profile's slot holds its own repository at `ROOT/checkout`, with no
remote and nothing shared with the store. wi seeds it at claim from a bundle
of the item's branch, its upstream and the integration branch, which appear
in the clone as `refs/heads/BRANCH`, `origin/self`, `origin/upstream` and
`origin/INTEGRATION`. Every Git command wi runs on the checkout, and every
file it reads or writes there, goes through the driver's `exec`; the helper
`wi internal-slot-files` serves file reads and writes inside the slot.

```
wi placement profile add cloned --driver directory --checkout-mode clone --set dir=/tmp/wi-slots
wi new --place cloned --title 'Work in a clone' --start --agent-mode headless
```

Export makes a snapshot commit of the slot's work tree with a private index,
bundles it against what the store already has, and indexes it with
`index-pack --strict` into a temporary object directory inside the store,
with hooks off. Only a bundle naming exactly the snapshot ref, whose snapshot
has one parent and whose objects pass the checks, is accepted: its objects
then move into the store and its refs are set under `refs/wi/slot/ITEM/GEN/`;
a refused bundle leaves nothing. An export's time is when wi received it. The item's branch then moves by compare-and-swap from the head the
slot is known to contain. If the branch moved in the store meanwhile and the
slot's head does not contain it, the branch is left alone and the agent is
told to rebase onto `origin/self`. Commits, review captures, merges and
releases export; uncommitted changes and status are read from the latest
export and report its time.

Import sends the store's new commits as a bundle and moves the slot's remote
refs. When the item's own branch moved (a merge into it) and the slot holds
what it last exported, the slot's branch and work tree advance with a
two-tree read that keeps uncommitted edits; otherwise the agent is told to
rebase. Upstreams are refreshed when they move, before a merge of the item,
and when a merge request is refused for a conflict.

Git output wi reads from a slot is bounded (64 MiB per command), and so is
an export (512 MiB). Accepted exports are the item's own work and stay in
the store, so each item has a byte budget for them: 2 GiB of accepted packs
per 24 hours, counted across its claims and recorded in the store
(`wi/export-usage/ITEM.json`) so that a restart does not reset it. An export
beyond it is refused and leaves nothing. `wi placement doctor` on a clone profile also runs the
file helper in its throwaway slot and checks that the store's Git refuses a
bad object in an export; claiming a clone slot requires the latter. A clone
slot that cannot be reached cannot be closed unless forced: `wi close
--force` then tries one export, keeps the refs of the slot's last export in
the store (the warning names it) and leaves the slot for collection.

Commits wi makes in the slot (a workspace commit through the API, or
`wi close --commit-changes`) run the clone's own hooks inside the slot;
exchange with the store runs none. Clone slots are not trusted projects for agents, have no
host path (host processes start in `/`, direnv does nothing) and are not
reused.

## Process sandboxes

`seatbelt` (macOS, `sandbox-exec`) and `bwrap` (Linux, bubblewrap on the
daemon's PATH) are built into the daemon: no `[slot_drivers]` entry is
needed, and one of the same name replaces the built-in. Each is offered only
on its own platform. They describe kind `sandbox` and isolation `process`,
and accept only checkout mode `clone` with reuse `none`. `bwrap` is written
and unit-tested but has not run on Linux yet: treat it as unverified.

```
wi placement profile add sandboxed --driver seatbelt --checkout-mode clone --isolation process --set dir=/Users/me/.wi-slots
wi placement doctor sandboxed
wi new --place sandboxed --title 'Work in a sandbox' --start
```

Every process of the slot runs on the daemon's host under a policy that
denies by default. It allows:

- the slot's root (`DIR/SLOT/root`: the clone, a private home and tmp),
  read and write;
- reading `/` as a literal, the system's libraries, data and configuration;
- running an enumerated set of executables, each with what it loads (its
  dynamic libraries, its script interpreter, its whole Nix closure): the
  shells, Git and base tools found on the daemon's PATH, the profile's
  `executables`, and what wi grants per exec (its own executable, an agent
  driver). They are linked into a read-only `bin` first on the slot's PATH.
  Programs the slot writes itself run only with `exec_slot`;
- what wi grants each exec, by exact path: for an agent, its runtime socket
  directory (listen), its credential file (read), its conversation and log
  (write) and the daemon's API socket (connect); for a command run as the
  item, its credential and the API socket;
- the network rule: `https` (the default: name resolution and outbound TCP
  443), `outbound`, or `none`. bwrap cannot filter ports: anything but
  `none` shares the host's network;
- pseudo-terminals, for the private tmux a TUI agent runs in
  (`terminals`, on by default). Terminals that exist when an exec starts are
  denied, so a slot cannot write to the user's.

Paths are resolved before the policy is written. Nothing else of the host is
reachable: wi's data root and database, the operator's credential, other
items' credentials and slots, the coordinator's private socket, the user's
tmux, and the home directory with agents' configuration. The daemon's
environment does not cross: a process gets wi's `WI_*` variables, the
repository's variables, the profile's `pass_environment`, `TERM` and
`COLORTERM`, and the sandbox's own `HOME`, `TMPDIR`, `PATH` and `SHELL`.

Settings:

| Setting | Meaning |
| --- | --- |
| `dir` | Holds the slots. Absolute; keep it short. |
| `executables` | Names on the daemon's PATH or absolute paths, added to the defaults. |
| `read`, `write` | Further host paths, a file exactly or a directory with what is under it. Broad ones (`/`, `/Users`, a home directory) are refused. |
| `home` | Paths in the slot's home linked to host files when the slot is created, such as an agent's login. Their targets are readable; list them in `write` too when the agent updates them. |
| `environment` | Variables for every process; `{root}`, `{home}` and `{tmp}` expand. Not for secrets. |
| `network` | `https`, `outbound` or `none`. |
| `exec_slot` | Allow running files from the slot. |
| `terminals` | Allow pseudo-terminals (default true). |

An agent's login is the user's choice to share. For Claude on macOS:

```
--set 'executables=["claude"]' \
--set 'home={".claude/.credentials.json": "/Users/me/.claude/.credentials.json"}'
```

Claude then runs with a private configuration directory in the slot, seeded
with onboarding done and the checkout trusted, and its temporary files in
the slot. Pi needs `~/.pi/agent/auth.json` through `home` and `write` (and
`auth.json.lock` in `write`); a Pi from Nix also needs `NIX_SSL_CERT_FILE`
in `pass_environment` and its CA file in `read`. A TUI agent runs in a
private tmux server whose socket is in the agent's runtime socket
directory; the item's terminal attaches to it. A terminal opened on the
item runs the slot's own login shell, with no credential. Running a command
as the operator (`RunCommandAsMe`) is refused on a sandbox.

## Protocol

The public contract is `slotdriver/protocol`, package `slotprotocol`, version
3. It rejects the former box protocol and version 2, which carried the exec
request in an environment variable. Invoke an executable as
`COMMAND... OPERATION`. Control operations receive one bounded JSON request
on stdin and return one bounded JSON response on stdout. Both carry the
protocol version; diagnostics go to stderr.

Operations are `describe`, `config.validate`, `create`, `status`, `start`,
`stop`, `destroy`, `list`, and `exec`. Validation is stateless. Every request
carries the profile settings. Create is idempotent by slot ID, destroy is
idempotent, and missing is an ordinary status. List is scoped to the random,
durable installation owner. Slot labels identify owner and slot, not item or
claim generation. wi also asks for `wi.repository`, the repository whose
claim reserved the slot; collection uses it to hold back only that
repository's claims while it checks and destroys the slot.

For `exec`, the JSON request arrives on file descriptor 3, read to end of
file, so stdin, stdout and stderr remain process streams. The request carries
the process's whole environment, and an agent's commonly exceeds what one
environment variable or argument may hold (128 KiB on Linux); like other
requests it is bounded at 4 MiB. The driver closes descriptor 3 after reading
it, so the process in the slot does not inherit it; `slotprotocol.Run` does
this, and a shell driver can read it with `request=$(cat <&3); exec 3<&-`.
The process receives only the variables in the request, on top of whatever
the slot itself defines: wi sends an empty environment when it has none to
pass, never its own. Exit status is preserved; 255 means driver failure. The
request includes argv, optional argv0, environment, working directory, TTY
choice and whether to stop descendants after the foreground exits. On
cancellation the client sends TERM to the driver process group, then KILL
after a grace period. The driver must stop its slot-side process group too.

An exec request may carry `grants`: host paths with an access (`read`,
`write`, `connect`, `listen`, `execute`), at most 64, absolute and clean,
never `/`. Enclosing drivers add them to the exec's policy; drivers that
enclose nothing ignore them.

A description declares kind, platform-independent capabilities, and
isolation. Capabilities include mounts, sockets, stopping with files retained,
persistence and terminal allocation. Platform OS and architecture come from
create. Status may report an address.

Use `slotdriver/slotdrivertest.Run` against a driver executable. The host and
directory implementations run this same kit. Tests cover lifecycle
idempotency, owner-scoped listing, refusal of another protocol version,
stream and exit-status preservation, a 256 KiB environment and the request
descriptor not reaching the process, capability behavior, stopping
descendants after the foreground process, and cancellation. Driver-specific tests also cover
malformed responses, size limits, path escape, symlink substitution and
process descendants.

## Claims and maintenance

The claim pins driver command, settings, PATH, platform, handle and slot
identity before use. The reservation is saved before create. Retrying an
interrupted create finds the same driver resource even if the profile was
edited or removed. A ready claim uses its pinned settings, not the current
profile. The pinned command keeps running for that claim, and collection
keeps invoking it, after the driver is removed from `slot_drivers` or
pointed at another executable: removing a driver from the configuration does
not stop existing claims from using it. Release or close those claims first
to stop using a driver.

A profile that unclaimed open items name cannot be removed; the refusal names
them. Claimed items keep their pinned settings, and closed items do not hold
a profile back: reopening one whose profile is gone fails with "not found",
and moving an item that held a claim to another profile is a later
milestone.

`doctor` and `collect` are daemon jobs. Doctor requires write on its placement
profile and checks a throwaway slot, then destroys it even after cancellation.
The job reports structured checks and bounded logs. Additional `--command`
arguments check command availability; they are not shell code. A completed
check can have `ok = false`; the CLI reports that as failure. Profile readers
may observe doctor jobs, and profile writers may cancel them. Other job
cancellation rules are unchanged.

Collect requires installation administration. It lists driver resources
before rereading claims, preserves every reservation (reading the claims
again under the slot's repository's slot-assignment lock just before each
destroy, so a claim reserving a deterministic slot ID meanwhile keeps it), skips active doctor
slots, and never collects another installation's resources. Sources are
remembered transactionally before create, so profile deletion or a forced
close cannot hide an orphan. Source history is bounded to 1024 distinct
configurations; hitting that bound refuses new source registration rather
than forgetting collection information. This is source discovery, not the
pool records planned for milestone 7. A source that can no longer be invoked
or listed, such as a driver removed from the configuration, is skipped with a
warning and its slots are left alone.

A normal close fails if driver cleanup fails, and the claim stays in state
`destroying`: it runs no more commands, and a later close or release checks
the host worktree again and retries only the destroy. Forced close of a clean
worktree may clear the claim and report a warning, leaving the driver
resource for collection. Dirty work is still refused.

## Setup

Bundled setup and files plugins use slot `Exec` and `Put`. Repository
configuration still comes from the integration branch in the owned store.
Repository files are read from host-owned storage and uploaded through `Put`.
`WI_FILES` points at a private staging directory inside the slot. It is
excluded from capture and commits before upload and cleaned with a bounded,
non-cancelled cleanup context. An interrupted staging directory stays
excluded. `Put` fences the claim and rejects path escape, symlink traversal,
Git metadata, unsupported modes and oversized uploads.

This changes setup capabilities only. It does not implement the separate
plugin redesign or make an operator's plugin executable untrusted.
