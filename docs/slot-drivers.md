# Placements and slot drivers

A placement profile is a coordinator record naming a slot driver, its
settings, a checkout mode (`worktree` or `clone`), a declared isolation
(`none`, `process`, `container`, `vm`). It has no reuse setting: every
driver whose slots persist and can be stopped reuses them (see [Slot reuse](#slot-reuse)). `local` is the
built-in, immutable profile over the `host` driver: a reusable worktree of
the store on the daemon's host. A slot's driver is one of:

| Driver | Isolation | Checkout | Notes |
| --- | --- | --- | --- |
| `host` | `none` | `worktree` | Built in; takes no settings. |
| `seatbelt` (macOS), `bwrap` (Linux) | `process` | `clone` | Built in; see [Process sandboxes](#process-sandboxes). |
| `docker`, `apple` (macOS) | `container`, `vm` | `clone` | Built in; see [Containers and VMs](#containers-and-vms). |
| `ssh` | `none` | `clone` | Built in; see [Remote machines](#remote-machines). |
| `kubernetes` | `container` | `clone` | Built in; see [Kubernetes](#kubernetes). |
| configured executable | what it declares | `worktree` or `clone` | Trusted operator code speaking the [protocol](#protocol). |

Configured drivers are registered in the installation configuration:

```toml
[slot_drivers.directory]
command = ["/absolute/path/to/directory"]
```

A driver outside wi needs nothing of wi but the public packages under
`slotdriver/`; see [Write a slot
driver](src/content/docs/guides/slot-driver.md). It runs as the daemon's user
and is never taken from a repository's files. `wi placement drivers` says who
declares each driver's isolation: wi for its own, the configured executable
for any other. `wi placement drivers DRIVER` lists its settings.

`directory` is a test driver, built with
`go build -o /tmp/directory ./internal/apitest/directory`. It isolates
nothing. Its setting is `dir`, an absolute directory holding per-slot
metadata and scratch roots. In worktree mode the Git worktree stays in wi's
worktree pool and commands run through the driver in that shared worktree.

```
wi placement drivers
wi placement profile add development --driver directory --set dir=/tmp/wi-slots
wi placement profile list
wi placement default development --repo REPOSITORY
wi placement doctor development --command go
wi placement collect
wi placement collect --profile development --repo REPOSITORY
wi new --place development --title 'Test the environment' --start --agent-mode headless
wi start ITEM --place development
wi access grant --item ITEM --on-placement-profile development --level write
```

`add` refuses an existing name and `put` replaces the complete profile; both
are fenced by the profile list's revision. `remove` refuses `local`, a
repository's default, and a profile that open items without a claim name
(the refusal lists them). `wi placement default '' --repo REPO` clears a
repository's default, whose new items then get the installation's:
`local`, unless `wi placement default PROFILE --installation` chose another.

An item's profile is the one named at creation or start (`--place`), else
the creating agent's own profile for a delegation, else the repository's
default, else the installation's, else `local`. `wi start --place` is accepted
only before the item's first claim.

Access to a profile is its own target (`--on-placement-profile`), separate
from agent profiles. Listing shows the profiles the caller may view; placing
an item needs write, checked again when the workspace is claimed; changing
or removing a profile needs manage; creating one, and changing a profile's
environment or a sandbox profile, is the installation admin's. A
repository's default is its repository admin's. An agent holds write on its
own item's profile, and cannot place work in less isolation than its own.

What a profile may say:

- It cannot claim more isolation than its driver describes; an unknown
  level is refused. A shared worktree claims none whatever the driver.
- Checkout mode `worktree` needs a driver that mounts host paths. `clone`
  needs none and is refused on `host`.
- `host` takes no settings.
- `pass_environment` is validated and pinned. Enclosing slots (sandboxes,
  containers, VMs) apply it; a process in another driver's slot receives
  only the variables wi sets.
- A non-enclosing driver slot allocates no terminal, so its agents run
  headless.

## Profile environment

A profile's environment (`wi env set --place PROFILE NAME=VALUE`) sets
variables for the agents, setup commands, `wi run` commands and terminals of
items placed with it, whatever the driver, the built-in `host` included. They
apply over the daemon's environment and direnv, and under the repository's
default environment and the item's named one, and cross into an enclosing slot
like those. They are pinned on each claim when it is made: editing the
profile changes later claims only. Changing a profile's environment is the
installation admin's, since it acts on every item placed with it. Values are
visible to whoever may view the profile: name paths, not secrets.

For example, items placed with a reviewer profile can run `gh` as a bot,
whose token a service keeps fresh in its own gh configuration directory:

```bash
wi placement profile add reviewer --driver host
wi env set --place reviewer GH_CONFIG_DIR=$HOME/.config/reviewer/gh
```

A prompt template's `placement: reviewer` frontmatter creates its items
with that profile, unless the creation names one with `--place`.

## Secrets in a placement's environment

An agent's login belongs in its account (`wi account login`, see the agents
concepts page), not in a placement profile: the agent profile names the
account, and the account holds one credential per placement, which wi gives
the agent (for Claude, a setup-token in `CLAUDE_CODE_OAUTH_TOKEN`). For an
agent in an enclosed slot (a sandbox, a container, a VM), which has no login
of the host's:

```bash
wi account add claude/box
claude setup-token              # prints a token valid for about a year
wi account login claude/box --place box   # paste it; read from standard input, not echoed
wi placement profile put box --driver docker --checkout-mode clone \
  --set image=wi-slot
wi agent profile put claude-box --driver claude --account claude/box
```

A profile's `environment_secrets` (`wi env set --place PROFILE NAME --secret
SECRET`) are for the other tokens everything placed with it needs, such as a
GitHub token: each gives it the value of a secret the daemon stores, in
variable `NAME`. A token for one kind of work rather than one place belongs in
a [named environment](src/content/docs/concepts/workspaces.md#named-environments):

```bash
wi secret set gh-bot            # paste it; read from standard input, not echoed
wi placement profile put box --driver docker --checkout-mode clone \
  --set image=wi-slot
wi env set --place box GH_TOKEN --secret gh-bot
```

They apply under the account's token when both set the same variable. A
profile that maps a driver's own login variable (`CLAUDE_CODE_OAUTH_TOKEN`)
still works; `wi daemon doctor` notes that accounts are the intended route.

A Claude OAuth login cannot be shared between hosts: its refresh token
rotates, so the first host that refreshes logs the others out. A
setup-token never refreshes. Use one per placement profile, in practice one
per host, so that a compromised host's token is revoked without affecting
the others.

Secrets (`wi secret set|list|delete`, the API's `SecretService`) are the
installation admin's, and no response carries a value: `wi secret list`
shows names and when each was set, and warns of those set more than about
eleven months ago, as does `wi daemon doctor`, which also names the secrets
profiles map that are not set, and the profiles that map an agent's login
variable instead of using an account. Each is a mode-0600 file in a 0700
`secrets` directory under the data root, written whole by a rename; not in
the database or its events. Names are 1 to 64 lowercase letters, digits,
`-` or `_`.

A profile holds only the secret's name, pinned on each claim like its
`environment`; changing the mapping is the installation admin's. The value
is read by the agent's runtime host as it starts the agent, and goes only
into the agent driver's environment, which the agent inherits: not the
claim, the runtime's record, its log, a tmux session or a command line.
Setup commands, `wi run` commands and terminals get it the same way. In an
enclosed slot the variable crosses like the profile's `environment`; over the relayed transport the
value travels on the slot channel into the agent's process, and is written
nowhere in the slot. Starting an agent whose placement names a secret not
set fails with `FAILED_PRECONDITION`, naming the variable and the secret.

The slot is trusted with its own token: the agent, and anything it runs, can
read it from its environment. It reaches no other placement's slot.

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
kept in the slot as `.git/wi-export-index` so that the next export reads only
the files that changed,
bundles it against what the store already has, and indexes it with
`index-pack --strict` into a temporary object directory inside the store,
with hooks off. Only a bundle naming exactly the snapshot ref, whose snapshot
has one parent and whose objects pass the checks, is accepted: its objects
then move into the store and its refs are set under `refs/wi/slot/ITEM/GEN/`;
a refused bundle leaves nothing. An export's time is when wi received it. The item's branch then moves by compare-and-swap from the head the
slot is known to contain. If the branch moved in the store meanwhile and the
slot's head does not contain it, the branch is left alone, the export stays
under its quarantine refs, and the agent is told to rebase onto
`origin/self`. An export carries the slot's commits and everything
`git add -A` takes except attached copies: unlike a host review snapshot,
it cannot leave paths out by size, and is refused whole beyond its limit.
After an export wi trusts the exported head, never the head the slot
reports. Commits, review captures, merges and
releases export; uncommitted changes and status are read from the latest
export and report its time.

Import sends the store's new commits as a bundle and moves the slot's remote
refs. When the item's own branch moved (a merge into it) and the slot holds
what it last exported, the slot's branch and work tree advance with a
two-tree read that keeps uncommitted edits; otherwise the agent is told to
rebase. Upstreams are refreshed when they move, before a merge of the item,
and when a merge request is refused for a conflict.

Git output wi reads from a slot is bounded (4 MiB per command, 64 MiB for the listings that grow with a checkout: `ls-files`, `status`, `diff`, `ls-tree`), and so is
an export (512 MiB). Accepted exports are the item's own work and stay in
the store, so each item has a byte budget for them: 2 GiB of accepted packs
per 24 hours, counted across its claims and recorded in the store
(`wi/export-usage/ITEM.json`) so that a restart does not reset it. An export
beyond it is refused and leaves nothing. `wi placement doctor` on a clone profile also runs the
file helper in its throwaway slot and checks that the store's Git refuses a
bad object in an export; claiming a clone slot requires the latter. A clone
slot that cannot be reached, or fails its release checks, cannot be closed
or shelved unless forced: `--force` then tries one export (bounded to 30
seconds), keeps the refs of the slot's last export in the store (the warning
names it) and leaves the slot for collection. With `--destroy`, or for an
item made with `--fresh-slot`, it destroys the slot instead, as its release
would: the export refs keep what the slot last exported, so nothing more is
lost, and a VM whose filesystem went read-only does not linger as an orphan
for `wi placement collect`. A destroy that fails is a warning; the claim is
released all the same. Unlike a host worktree, a forced close thus releases
a dirty clone; its work stays in the export refs.

Commits wi makes in the slot (a workspace commit through the API, or
`wi close --commit-changes`) run the clone's own hooks inside the slot;
exchange with the store runs none. A clone on a non-enclosing driver is not
a trusted project for its agent; a sandbox's is, since what the project's
resources run has only the slot's powers. Clone slots have no host path
(host processes start in `/`, plugins get an empty checkout path); direnv
loads an enclosed one's `.envrc` inside the slot. Like every slot whose driver keeps it, they are kept warm between items; see
[Slot reuse](#slot-reuse).

## Slot reuse

Reuse is always on, and not a profile setting: every driver that declares
both the `persistent` and the `stop` capability has its slot kept warm at
release for a later claim, and the built-in `host` worktrees are reused
likewise. `persistent` says that the slot is still there for the next claim,
`stop` that nothing of the previous one runs in it. A driver without either
gets a new slot for each claim, destroyed at its release. A placement
profile stored with the former `reuse` field still loads; the value is
ignored and dropped when the profiles are next written. Every kind of slot
is cleaned by one rule at each claim of a warm slot:

1. What still runs in the slot is stopped. A container or VM is stopped and
   started again. A sandbox ends the process groups its execs left running
   (a server started in the background): each exec's group is tracked by
   its ID and its members' start times, so a group ID the system has since
   reused is never signalled; a process that started a session of its own
   is not tracked. The `directory` test driver does the same.
   Nothing stops a worktree as a whole: its release ends the processes that
   carry its claim in `WI_CLAIM_ID` (see [What the item left
   running](src/content/docs/concepts/workspaces.md#what-the-item-left-running)).
2. wi's own files for the previous item are removed from the slot's root:
   the conversation's copy (`ROOT/conversation`), runtime and command
   directories (`ROOT/r`, `ROOT/c`), the uploaded wi (`ROOT/bin`, uploaded
   again when next needed: what the slot held under another claim is not
   trusted) and an interrupted clone.
3. The checkout is reset (`git reset --hard`) and cleaned (`git clean
   -ffdx`) and is on the item's branch: a worktree is cleaned on its own
   HEAD before it switches, so that a file left where the new branch tracks
   one does not stop the switch; a clone's fresh Git directory is pointed at
   the branch, then reset and cleaned. Cleaning spares only the paths the
   repository keeps
   (`[workspace] keep` in its `.config/wi.toml` on the integration branch in
   the store; see [Kept paths](src/content/docs/reference/configuration.md#kept-paths)).
   A clone keeps its objects, not its Git state: its Git directory is made
   afresh around the previous objects (no refs, configuration, hooks, index
   or alternates of the previous item survive, so a filter, an alias,
   `core.fsmonitor` or a hooks path an agent set never runs for the next
   one), and the item's branches come in as a bundle, small since most
   objects are present. wi's Git runs for this with neither the slot's
   global nor its system configuration.
4. The rest of the slot is left as it is: its home directory, `~/.cache`,
   the Nix store, package caches.

The claim reports what it removed (see [Reusing a
slot](src/content/docs/concepts/workspaces.md#reusing-a-slot)).

Release keeps the slot only when it passes its checks: the per-claim files
are removed, a release marker (`ROOT/.wi-released`) is written, and the slot
is stopped. A claim takes a warm
slot only if it holds that marker; a slot left by a forced close or a crash
is destroyed instead, and the claim gets a fresh one with a warning. A slot
that cannot be parked at release is destroyed.

Before anything else, a claim checks that the warm slot can still be
written where wi writes: it makes and removes a directory of a name of its
own (`.wi-probe-CLAIM`) in the slot's root and, for a clone, in its checkout
and Git directory; a worktree is checked in its directory and its Git
administrative directory. `mkdir` follows no link the previous item may have
left, and nothing the previous item wrote is trusted. A slot that fails (its
filesystem read-only or full, a checkout replaced by a file or a link), or
whose driver cannot run the check, is destroyed, and the claim gets a new
slot with a warning that says why, for example `warm slot wi-01ab… had a
read-only filesystem (…); destroyed it and made a fresh slot`. This is how a
VM whose disk image is a sparse file on the host recovers from a host disk
that filled up: ext4 aborts its journal and remounts itself read-only, and
the slot is unusable until destroyed. A worktree with changes to tracked
files is someone's work: it is left with a warning rather than destroyed.

### Warm limit

A burst of parallel work leaves as many warm slots as it held, each a VM
disk of several gigabytes for a container or VM driver. A profile's warm
limit (`warm_limit`, `--warm-limit N`) bounds that: at most N released slots
of the profile stay warm for each repository. A release finds the slots
already warm (unclaimed slots of the profile and repository its driver
lists, or the repository's unclaimed worktrees) and, at the limit, destroys
its slot rather than parking it, with a warning; below it, the slot is kept
as before. Releases of one profile and repository decide one at a time, so
parallel releases do not overshoot.

- Unset, the limit is 4, the built-in `local` profile's included: a few
  items started one after another stay warm, and a VM profile's idle slots
  stay under about 16 GB per repository. It is per repository because a
  warm slot serves only its repository's claims: a per-profile cap would let
  one busy repository evict another's slots.
- 0 keeps no slot warm: every release destroys its slot.
- Worktrees are shared by every worktree profile of a repository: they count
  per repository, whichever profile released them, under the releasing
  profile's limit. A shared worktree's driver slot follows its worktree.
- The limit never refuses a claim, and slots already warm beyond a lowered
  limit stay until collected or taken; `wi placement collect --profile`
  destroys them at once.

The warm limit is distinct from the pool limit below: the pool limit counts
every slot of the profile (claimed and warm, across repositories) and
refuses a claim beyond it; the warm limit counts only released slots, per
repository, and decides at release.

Which warm slot a claim may take, its pool, is decided by labels the slot
was created with (`wi.profile`, `wi.settings`, `wi.environment`, `wi.pool`,
with `wi.repository`):

- the same repository and placement profile;
- the same named environment at the same revision, or none: a slot that ran
  with `prod` is never handed to an item without it, nor to one with another
  environment. Changing an environment's variables changes its revision,
  which retires its warm slots: the next claim of that environment destroys
  them;
- the same driver settings and command (a digest of them): a warm slot made
  from other settings is destroyed by the next claim of the profile, never
  reused. Rebuilding an image under the same name does not change the
  settings: collect the profile's warm slots to start from the new image;
- the same mounts, which for a relayed slot include its account's login
  directory.

A shared worktree's driver slot follows its worktree: it is taken again
with the worktree, under the same rules.

A profile's pool limit counts its warm slots with the claimed ones. A claim
that finds no slot of its pool and would exceed the limit destroys warm
slots of other pools of the profile to make room, and is refused only when
every slot of the profile is claimed.

### Destroying instead of reusing

Three operations start from a new slot instead of a warm one. They are
defined on the slot, as the cleaning rule is, and work for every kind:

- `wi workspace release --destroy ITEM` (API `ReleaseWorkspaceRequest.destroy`),
  and the same flag on `wi shelve` and `wi close`: the item's uncommitted
  changes are kept first (committed to its branch in a worktree; committed
  in the clone and exported to the store), so a dirty slot is no reason to
  refuse; then the slot is destroyed rather than parked. The item gets a new
  slot at its next claim. A driver slot whose destroy fails keeps its claim,
  marked as being destroyed, as any failed release does: retry the release,
  or force a close. A worktree that cannot be removed once its claim is
  released and the work kept is reported (the release stands; `release`
  fails with a partial outcome, shelve and close warn) and left for
  `wi placement collect --profile local`.
- `wi new --fresh-slot` (`CreateItemRequest.fresh_slot`, recorded on the
  item as `Checkout.fresh_slot`): each claim of the item makes a new slot,
  never taking a warm one, and its release destroys it. A fresh driver slot
  carries no pool labels, so no other claim could take it.
- `wi placement collect --profile NAME [--repo REPO]`
  (`CollectSlotsRequest.profile`, `repository_id`): destroys the profile's
  warm slots, those of one repository when named. `local` names the host
  worktrees no claim holds; one with changes to tracked files is left with a
  warning. Without `--profile`, collect destroys only orphans: slots no
  claim names that no existing profile's pool keeps (a slot without pool
  labels, or pooled for a profile since deleted). It lists slots before it
  reads the claims, and checks the claims again under the repository's
  slot-assignment lock, so a slot being created or taken is never
  collected.

What destroying removes:

| Slot | Destroyed | Not reset |
| --- | --- | --- |
| Host worktree | The worktree directory with its kept paths (`git worktree remove --force` after the retained-changes commit, then `git worktree prune`; a directory Git refuses is moved aside and removed); the next claim adds a new worktree from the store | The user's home directory and caches, which are the machine's, not the slot's |
| Sandbox | The slot's directory: its clone and its private home | What the profile grants outside it (a `write` path, a shared login) |
| Container, VM | The container or VM and its filesystem | A mounted login directory |

An item's work is never in question: its branch is in the store, and a slot
is exported before it is destroyed.

### Limits of reuse

Reuse is for items trusted alike: a placement profile is a trust level (see
[A placement profile is a trust
level](src/content/docs/concepts/workspaces.md#a-placement-profile-is-a-trust-level)).
What one item left in the home directory or a cache, the next one uses: a
changed `~/.gitconfig`, a poisoned build cache, a token a tool saved under
`~/.config`, an agent's own history in its configuration directory. The
pool key approximates trust (same repository, profile, named environment
and settings); it does not separate items of one profile from each other.
Items that share a profile also share its agent login, variables and
secrets, with or without reuse. In `local`, a worktree shares the
repository's store, so every branch is visible, and an agent can read other
conversations on disk. Reuse is not a defence between hostile items: put
work of another trust level in a profile of its own, destroy a slot an
item misbehaved in, and collect a profile's warm slots when you no longer
trust them. Secrets in a slot are accepted as they are without reuse.

## Process sandboxes

`seatbelt` (macOS, `sandbox-exec`) and `bwrap` (Linux, bubblewrap on the
daemon's PATH) are built into the daemon: no `[slot_drivers]` entry is
needed, and one of the same name replaces the built-in. Each is offered only
on its own platform. They declare isolation `process`,
and accept only checkout mode `clone`. wi's CI runs the
same isolation tests on both.

`bwrap` needs bubblewrap on the daemon's PATH and, unless the profile's
network is `none`, `pasta`, `ip` and `unshare`: Debian's and Ubuntu's packages
`bubblewrap`, `passt`, `iproute2` and `util-linux`. It also needs
user namespaces, which Ubuntu 23.10 and later keep from unprivileged programs:
saving a profile then fails and says so. Give bwrap an AppArmor profile that
allows `userns`, or allow them for every program:

```
sudo sysctl kernel.apparmor_restrict_unprivileged_userns=0
```

```
wi placement profile add sandboxed --driver seatbelt --checkout-mode clone --isolation process --set dir=/Users/me/.wi-slots
wi placement doctor sandboxed
wi new --place sandboxed --title 'Work in a sandbox' --start
```

Besides isolation, the doctor checks that a TUI agent can start in a slot:
it runs the agent's private tmux in a pseudo-terminal, and in its pane wi's
own executable opening a runtime log granted as a file, as an agent's driver
does. A failure is a warning, not a refusal (`terminals` may be off on
purpose): it names why, and the profile's agents then run headless only.

Every process of the slot runs on the daemon's host under a policy that
denies by default. It allows:

- the slot's root (`DIR/SLOT/root`: the clone, a private home and tmp),
  read and write;
- reading `/` as a literal, the system's libraries, data and configuration;
- running the host's programs. By default (`executables_default` is
  `system`) that is everything in the system's directories (`/bin`,
  `/sbin`, `/usr/bin`, `/usr/sbin`, `/usr/libexec`, the Command Line Tools
  and Xcode's developer directory), in `/nix/store`, in the package
  prefixes `/usr/local`, `/opt/homebrew` and `/opt/local` except their
  `etc` and `var` (where Homebrew's services keep configuration and data,
  credentials and databases among them), and in every directory on the
  daemon's PATH outside the home directory and those state directories,
  read and run whole, and on the slot's PATH in the daemon's order. A PATH directory inside the home
  directory (`~/.local/bin`, `~/go/bin`) is never granted whole: each of its
  programs is, with what it loads, linked into the slot's `bin`, and the
  rest of the home directory stays out of reach. With `executables_default`
  `listed`, the slot runs only an enumerated set: the shells, Git and base
  tools found on the daemon's PATH and the profile's `executables`. Either
  way the profile's `executables` and what wi grants per exec (its own
  executable, an agent driver) are added, each with what it loads (its
  dynamic libraries, its script interpreter, its whole Nix closure), and
  linked into a read-only `bin` first on the slot's PATH. Programs of the
  slot itself (the checkout's scripts, installed packages' tools, built
  tests) run too, unless the profile is `listed` or sets `exec_slot` to
  false: an interpreter the slot may run could run them anyway. Running a program grants it
  nothing more: it runs under the same policy, so `osascript`, `open` or
  `security` reach no other application, nor the Keychain;
- what wi grants each exec, by exact path: for an agent, its runtime socket
  directory (listen), its credential file (read), its conversation and log
  (write) and the daemon's API socket (connect); for a command run as the
  item, its credential and the API socket;
- the network rule: `https` (the default: name resolution and outbound TCP
  443), `outbound`, or `none`. bwrap cannot filter
  ports: `https` there is `outbound`. Its slots have a network of their own,
  which reaches others but none of the addresses this machine has when a
  process starts;
- with `localhost`, serving and connecting to ports of this machine. A bwrap
  slot has a loopback of its own without it;
- connecting to the host's Unix sockets named in `connect`;
- pseudo-terminals, only for the private tmux a TUI agent runs in
  (`terminals`, on by default). Headless agents, commands and the slot's
  shell get none.

Paths wi grants are granted as named: a link a slot left at a granted path
(its conversation or socket directory) is refused, never followed to its
target. Seatbelt also refuses symbolic and hard links created in the host
paths an exec may write, and wi's own readers and writers of those paths
(conversations, runtime logs, runtime sockets) open them without following
any link, so a slot cannot point trusted code at a host file.

Paths are resolved before the policy is written. Nothing else of the host is
reachable: wi's data root and database, the operator's credential, other
items' credentials and slots, the coordinator's private socket, the user's
tmux, and the home directory with agents' configuration. The daemon's
environment does not cross: a process gets wi's `WI_*` variables, the
repository's variables, the profile's `environment` and `pass_environment`, `TERM` and
`COLORTERM`, and the sandbox's own `HOME`, `TMPDIR`, `PATH` and `SHELL`.
The daemon's certificate bundle variables (`SSL_CERT_FILE`,
`NIX_SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`,
`NODE_EXTRA_CA_CERTS`, `GIT_SSL_CAINFO`) cross too, each naming a file
outside protected paths, which the slot may read: Nix's programs find no
certificates without them.

### What a repository's tools need

Tried with real toolchains on macOS. With the default settings, a slot runs
the checkout's scripts, Git commits, `npm install` and package scripts, Go
builds and tests, C compilers, `make`, Python virtual environments, `gh` and
HTTPS downloads. The checkout's `.envrc` is loaded with the slot's direnv. The
rest needs a setting, or another placement:

The table is macOS's. With `bwrap`, local servers work by default, on the slot's
own loopback; `/tmp` is the slot's own; and what is refused mostly looks
missing (`No such file or directory`).

| Refused by default | To allow it |
| --- | --- |
| Tests and tools that serve or reach a local port (`listen`: `EPERM`) | `--set localhost=true`. The ports are the machine's: the slot then reaches every local server, databases without a password and `wi web` on a port among them, and `wi web` does what it is asked as you. Serve it on a socket (`wi web --socket`) when you allow this. A server the slot binds to every address may be reached from the network, as one you run yourself. |
| Nix (`/nix/var/nix/daemon-socket/socket`: not permitted) | `--set connect=/nix/var/nix/daemon-socket/socket`. Builds run in Nix's daemon, outside the sandbox; a user in Nix's `trusted-users` can make it do anything as root. A flake with its lock file works; resolving a new input can fail (`opening directory '/Users'`), as Nix opens each directory above its cache: lock it on the host. |
| Docker | Its socket gives control of the machine. Use a [container placement](#containers-and-vms), or `connect` for work you trust that much. |
| Files in `/tmp` | Nothing: tools that honour `TMPDIR` use the slot's own. |
| `ps` and other set-user-ID programs | Nothing: macOS runs none in a sandbox. |
| Other files of the machine | `read` and `write`. |

An agent in a sandbox is told what the sandbox refuses, and to ask you rather
than look for a way around it. A command you run that fails with what looks
like a refusal says the same. A profile's settings are pinned on a claim: a
change applies once the item's slot is claimed again (`wi shelve`, then
`wi start`). `wi move --place local ITEM` takes the item out of the sandbox
with its work.

Limits of `process` isolation, by design:

- `https` means anything listening on port 443 anywhere but this host:
  other machines on the local network and internal services included. With
  an agent's login in the slot, that is an exfiltration path: what the
  agent reads, it can send to any HTTPS server. Use `none` when the work
  needs no network.
- The isolation protects the host from the agent, not the agent's own
  credentials from what it runs: a login shared through `home` is readable
  by every process in the slot, and one listed in `write` can be corrupted
  or replaced by them. Claude's refresh token is shared read only (the
  agent may then need a fresh login when it expires). Pi's `auth.json` is
  shared read-write, so a sandboxed Pi, or anything it runs, can change the
  user's Pi login; it cannot make it a link to another file.
- A TUI agent's private tmux may open terminal devices created after its
  exec started, the user's among them, and read what is typed there:
  Seatbelt matches terminal devices by pattern and cannot tell the ones the
  tmux made. Run untrusted work headless, or set `terminals` to false,
  which refuses TUI agents in the slot.
- Repository files (`wi repo files`), often secrets such as `.env`, are
  copied into every slot of the repository, as into a worktree. The network
  rule decides where they can go from there; the placement doctor names the
  repositories that default to a sandbox profile and have such files.
- `executables_default` `system`, the default, suits an agent the user
  would run on the host anyway: it gets the host's tools. For untrusted
  work use `listed`, which runs only an enumerated set; the placement
  doctor says which a profile uses.
- Running the system's programs makes their directories readable whole:
  the whole `/nix/store` among them, so any secret a derivation embedded
  is readable in the slot, and the network rule decides where it can go.
  A package prefix's `etc` and `var` stay out of reach.
- The machine is not hidden: `ioreg` lists the IOKit registry (the serial
  number, the hardware UUID) and `ifconfig` the network interfaces and
  their addresses.
- A process uses the terminal it was started in. A TUI agent's is its
  private tmux's pane, which keeps what the agent prints there: the private
  tmux takes no clipboard from it (OSC 52), passes no sequence through to
  the user's terminal, and sets no title. The slot's own shell, in the
  item's terminal, writes to the user's tmux directly, whose own
  `set-clipboard` and `allow-passthrough` decide.

Settings:

| Setting | Meaning |
| --- | --- |
| `dir` | Holds the slots. Absolute; keep it short. |
| `executables` | Names on the daemon's PATH or absolute paths, added to the defaults. |
| `executables_default` | `system` (the default): the system's, package managers' and the daemon's PATH programs. `listed`: only the shells, Git, base tools and `executables`. |
| `read`, `write` | Further host paths, a file exactly or a directory with what is under it. Refused: `/` and top-level directories; the home directory, a directory directly in it and its secret directories (`~/.ssh`, `~/.gnupg`, `~/.aws` and the like); wi's own data, configuration, state, cache and runtime directories, and anything above them. |
| `home` | Paths in the slot's home linked to host files when the slot is created, such as an agent's login. Their targets are readable, under the same refusals as `read`; list them in `write` too when the agent updates them. |
| `environment` | Variables for every process; `{root}`, `{home}` and `{tmp}` expand. Not for secrets. |
| `network` | `https`, `outbound` or `none`. |
| `localhost` | Serve and reach ports of this machine (default false). With `bwrap` the slot then shares the machine's network, whatever `network` says; without it, it has ports of its own. |
| `connect` | Unix sockets of the host the slot may connect to, under the same refusals as `read`. One that does not exist is skipped. |
| `exec_slot` | Run files from the slot (default true; false with `executables_default` `listed`). `bwrap` always allows it. |
| `terminals` | Allow pseudo-terminals to a TUI agent's private tmux (default true); false refuses TUI agents. |

An agent's login is the user's choice to share. For Claude on macOS:

```
--set 'executables=["claude"]' \
--set 'home={".claude/.credentials.json": "/Users/me/.claude/.credentials.json"}'
```

The slot's home gets the Git identity of the daemon's user (`user.name`
and `user.email` of the host's global configuration) when the slot is
created, so commits in the slot carry it as in a host worktree; the
checkout's own configuration overrides it. A merge checks for an identity
before it starts: its commit is the merger's.

Claude then runs with a private configuration directory in the slot, seeded
with onboarding done and the checkout trusted, and its temporary files in
the slot. Pi needs `~/.pi/agent/auth.json` through `home` and `write` (and
`auth.json.lock` in `write`). A TUI agent runs in a
private tmux server whose socket is in the agent's runtime socket
directory; the item's terminal attaches to it. A terminal opened on the
item runs the slot's own login shell, with no credential. Running a command
as the operator (`RunCommandAsMe`) is refused on a sandbox.

Creating a sandbox profile, changing one, or turning a profile into one is
the installation admin's: its settings decide what every item on it
reaches, and `executables` accepts any program. Manage on a sandbox profile
lets a grantee use, grant and remove it, not widen it.

A slot is enclosed (its environment filtered, its execs granted paths, a
command as the operator refused) unless it says otherwise: only one that
shares the host's sockets, and whose driver declares no isolation, is not. A
profile that claims less isolation than its driver enforces changes nothing
here.

## Containers and VMs

`docker` and `apple` (Apple's `container`, macOS only, one lightweight VM per
slot) are built into the daemon, like the sandboxes: a `[slot_drivers]` entry
of the same name replaces the built-in. `docker` is offered everywhere and
`apple` on macOS; their CLI is looked up on the daemon's PATH when used, and
a missing one fails the operation (`wi placement doctor` reports it). They
declare isolation `container` and `vm`, share one core and take checkout mode
`clone`.

```
scripts/build-slot-image --engine docker
wi placement profile add box --driver docker --checkout-mode clone --isolation container --set image=wi-slot
wi new --place box --title 'Work in a container' --start --agent-mode tui
```

Settings: `image` (required), `network` (an engine network; `none` for no
network; `host` is refused), `user`, `cpus`, `memory`, `pull` (docker only:
`missing`, `always`, `never`) and `cli` (the engine's executable). The docker
driver reaches the engine through the daemon's `DOCKER_HOST` or docker
context. A slot is a container named `wi-SLOT` that only idles; everything
runs in it with the engine's `exec`. Its root is `/wi`, owned by the slot's
user. The container has no Linux capabilities but root's `CAP_CHOWN`, which
wi uses once to give that user `/wi`; a docker slot also runs with
`no-new-privileges` and at most 4096 processes. wi's own commands in the
container run `/bin/sh` with a system `PATH`, never one the slot's user can
write, and stop processes as that user.

The image provides `sh`, Git, the agents' CLIs and tmux for TUI agents.
`scripts/slot-image/` is a prepared image (Debian with Node, Git, tmux,
ripgrep, Claude Code, Pi and Codex at the version wi's Codex driver was
tested with, user `wi`), built with `scripts/build-slot-image
[--engine docker|apple|both] [TAG]`. It tags the same name on each engine it
builds for, `wi-slot` (`wi-slot:latest`) unless TAG says otherwise, and
builds for both engines by default; the docker engine is the one the docker
CLI reaches where the script runs (`DOCKER_HOST` or its context), which
should be the daemon's. A profile's `image` setting names the image, so one
name serves profiles of either driver: rebuild it on each engine after
changing `scripts/slot-image/`, and new slots use it.

Both drivers mount host paths (`mount` capability, a bind mount at the same
path; Apple's over virtiofs). When its item's account has a login credential
on the placement, a slot mounts that account's login directory
(`logins/PLACEMENT/PROVIDER/NAME` under wi's state directory) read-write when
it is created, and no other account's: the account's login file (Pi's
`auth.json`) is then one shared file in every slot of the placement on that
account, and Pi's lock directory beside it orders their refreshes. A slot
made before the login, or for another account, cannot reach it: release the
item's workspace and start it again. With Docker on colima, wi's state
directory must be under a path colima shares into its VM (the home
directory, by default). Verified with Pi's own `auth.json` lock: concurrent
rotations from two docker containers, two Apple VMs and the host lost no update and read no stale login.

### Relayed transport

A container shares no sockets or files with the host, so its claims are
relayed (`transport` on the claim's placement; drivers without the `sockets`
capability, which requires checkout mode `clone`). wi uploads its own Linux
build into the slot (`/wi/bin/DIGEST/wi`, the `wi-OS-ARCH` installed next to
the daemon's executable), once per content and claim, and runs
`wi internal-slot-agent` there. The slot agent carries a
multiplexed channel (`internal/slotchannel`): processes, writes into the
slot, connections to sockets in the slot, and connections from the slot to
the host sockets wi chooses. The slot's platform names that build: only
`linux` or `darwin` on `amd64` or `arm64` is accepted.

A relayed agent's driver runs in the slot with the slot's paths for its
runtime sockets, log and conversation; its runtime host stays on the host.
Connections to its control socket on the host reach the driver's in the
slot; its event socket, its bootstrap socket and the daemon's API socket are
reached from the slot through the channel, so the agent's `wi` calls the API
as its item, with its credential written in the slot for the runtime's
life. Live content is served on the host from one subscription to the
driver's, however many readers follow it. A TUI agent runs in a private tmux
in the slot, which the item's terminal attaches to through a terminal exec.
`wi run` commands get a slot agent of their own.

The conversation's copy in the slot starts from the host's, which is
canonical: files the slot already holds (same size and end) are not sent
again, and each is streamed, at most 1 GiB. What the agent writes comes back
as it grows: the slot agent sends each file from where the host's copy ends,
or whole when the slot rewrote it, and the host writes only plain relative
paths under the conversation directory, bounded to 1 GiB a file, 4096 files
and 4 GiB together for a runtime's mirrors, what the host already held
included. The slot's copy replaces the host's canonical conversation, which
is what people read afterwards; as on the host, it is the agent's own record.
A runtime's files in the slot (credential, sockets, log, tmux socket) are
removed when it ends.

### Lost connections

The slot agent is a process of its own session in the slot, not a child of
the exec that started it. The host reaches it through a second small
process, `wi internal-slot-agent attach`, which an exec of the slot's driver
runs and which only carries bytes. When that exec dies, or the network
under it, the host runs another; the agent works on meanwhile.

- Everything between the two sides crosses a resumable link
  (`internal/slotlink`): each side keeps what the other has not
  acknowledged, and sends it again on the next connection. So driver events,
  API calls of the agent's `wi`, and conversation appends arrive once and in
  order, however often the connection is lost.
- While the host is away, the slot agent answers the driver's events itself
  and keeps them (at most 10,000; those a later one makes obsolete go
  first). A `wi` command of the agent waits. Output nobody takes is dropped
  beyond a buffer rather than blocking the agent.
- Each side sends a ping every 5 seconds; 20 seconds without a byte is a
  lost connection, so a network that swallows packets is noticed like one
  that resets them. The host tries again after 250 ms, then less often, up
  to every 15 seconds, for as long as the runtime lives.
- `wi agent status`, and `connection` and `connection_lost_at` of the API's
  `Agent`, say `reconnecting`, and `unreachable` after 30 seconds. The
  agent's status stays the last one known, and it is `online`: nothing
  crashed. Messages and other commands to it are refused until then.
  Its checkout is not inspected either; the last observation stands.
- Stopping the daemon breaks nothing of this: the link is held by the
  runtime's host, a process of its own. A new daemon is told what happened
  meanwhile, once, and takes the checkout back where a turn ended without
  one, or where the slot was out of reach. The agent's `wi` waits up to 30
  seconds for a daemon to answer before its command fails.
- After an install the hosts of running agents are of another build than the
  daemon, which takes nothing from them but events. So a host reports its
  connection and its end as events, and reconnects without asking the daemon
  about the claim.
- `wi agent runtime stop --force` does not wait for a slot out of reach. The
  agent there stops at its orphan timeout, when the item's agent is started
  again, or when the slot is released.
- The slot agent stops its agent when no host has come back for the
  profile's **orphan timeout** (`--orphan-timeout`, 24 hours unless set;
  between a second and 30 days), and removes the credential it held. The
  host learns so when it reaches the slot again, and reports the agent
  stopped, with the reason. A claim keeps the timeout its profile had when
  it was made. A command (`wi run`) is given at most 10 minutes.
- A slot agent that is gone when the host comes back (the machine restarted,
  the container was stopped) ends the runtime with a problem; the
  conversation written until then is collected from the slot, at once or by
  the item's next runtime.
- A TUI agent's private tmux is started by the slot agent, and lives on
  too; the terminal attaches to it again.

### Lost slots

A slot can be lost with everything in it, which is not the same as being out
of reach: wi takes a slot for lost only when its driver says it is `missing`.
The agent is then reported stopped, with the driver's reason (`the slot is
gone: pod ... has ended: Evicted: ...`), and `wi workspace release` says the
same.

What follows depends on the driver's `persistent` capability:

- A driver without it (`kubernetes`) loses slots as part of its use. The
  item's next start, or `wi workspace ensure`, gives up the lost claim and
  makes a new slot from the item's branch, with the item's conversation. It
  warns of what was lost, and tells the agent once it runs.
- A persistent slot that is missing may come back, with the disk it was on.
  Its claim stays until someone closes or shelves the item with `--force`.

Either way, what the slot had not exported is lost. A clone is exported when
a turn of its agent ends, so that is at most the work of the turn under way,
and of commands run since. Commits exported by then are on the branch.
Uncommitted changes of the last export are not put in the new slot; the
store keeps them in the commit the warning names.

### Limits

- The default network of either engine reaches the internet, the host's own
  services (through the engine's gateway, and `host.docker.internal` for
  docker) and the local network. wi itself needs no network in the slot.
  Use `network = none` when the work needs none; an agent that calls its
  provider's API needs a network until wi offers a filtered one.
- No agent login of the host's reaches the slot: only `pass_environment`
  variables cross. An agent needs a login in the image, or a token from a
  secret its profile names (see [Agent logins from secrets](#agent-logins-from-secrets)).
- Anything the agent runs can read what the agent can, its login included.
- Repository files, often secrets such as `.env`, are copied into every slot
  of the repository.

## Remote machines

`ssh` places a slot on a machine reached with the host's OpenSSH client. It
declares isolation `none`: the machine is another one than
the daemon's, but nothing separates the slots of one account on it. It takes
checkout mode `clone`, and its slots are relayed like a container's, so they
survive a [lost connection](#lost-connections). See the
[guide](src/content/docs/guides/ssh.md) for setting one up.

```
wi placement profile add build-box --driver ssh --checkout-mode clone \
  --set host=build.example.com user=me identity_file=/Users/me/.ssh/wi_box
wi placement doctor build-box
```

| Setting | Meaning |
| --- | --- |
| `host` | Host name, address, or alias of the OpenSSH configuration. Required. |
| `port`, `user` | As for `ssh`; the OpenSSH configuration's otherwise. |
| `identity_file` | The private key, an absolute path on the daemon's host. |
| `known_hosts` | The file that pins the machine's host key. |
| `ssh_config` | Another OpenSSH configuration than the daemon user's; `/dev/null` for none. |
| `root` | Directory on the machine for slots, `~/.wi-slots` unless set. Short: a slot's sockets are under it, and socket addresses are limited to about 100 bytes. |
| `options` | More OpenSSH options, from a list the driver allows. |
| `ssh` | The OpenSSH client, on the daemon's PATH unless set. |

The client never prompts: the key must need no passphrase or be in the
daemon's agent, and the host key must be known. The machine needs Linux with
`/proc` (tested against Alpine and Debian) or macOS on Apple silicon, a POSIX
shell, Git, tmux for TUI agents, and the agents themselves. It needs no wi:
wi uploads its own build for the machine's platform. A login shell that prints something for
non-interactive sessions is refused with what it printed.

A slot is a directory `ROOT/SLOT` holding what the driver records and `w/`,
the slot's root. Stopping a slot stops every process that carries its
marker in the environment; destroying it removes the directory. macOS hides
the environment of the programs Apple ships, `sh` among them. There a stop
also takes the descendants of the processes it knows, the process groups of
the slot's execs, and orphans that hide their environment and work in the
slot's directory. Slots are
reused by the rules of [Slot reuse](#slot-reuse). Commands and their
environment cross on the client's standard input, never on a command line,
where other users of the machine would see them. Execs share master
connections, eight sessions each, so that a server's `MaxSessions` and
`MaxStartups` are not reached.

Limits:

- There is no isolation: an agent can read what its account on the machine
  can: every slot of the account, whichever placement profile made it, with
  the logins and secrets in them. Two profiles for one account are one trust
  level. Use an account for wi alone, and one for each trust level.
- A process that dropped its environment (`env -i`) outlives a stop on Linux.
  On macOS, so does a program of Apple's that is an orphan, left its process
  group and works outside of the slot.
- Macs with an Intel processor are not supported: no build is made for them.
- Where systemd-logind has `KillUserProcesses=yes`, it kills the slot agent
  when the last connection closes: `loginctl enable-linger USER`.
- wi sets the slot's Git identity to the daemon user's only when the
  account has none.
- An agent on PATH for your login shell may not be for wi's commands: set
  PATH with `wi env set --place PROFILE PATH=...`.

## Kubernetes

`kubernetes` makes each slot a pod of a cluster, reached with `kubectl`. It
declares isolation `container`, takes checkout mode
`clone`, and its slots are relayed like a container's, so they survive a
[lost connection](#lost-connections). See the
[guide](src/content/docs/guides/kubernetes.md) for setting one up.

```
wi placement profile add cluster --driver kubernetes --checkout-mode clone \
  --isolation container \
  --set image=registry.example.com/wi-slot:1 context=work namespace=agents cpus=2 memory=4Gi storage=20Gi
wi placement doctor cluster
```

| Setting | Meaning |
| --- | --- |
| `image` | The slot's image, as for [containers](#containers-and-vms): `sh`, Git, the agents, and tmux for TUI agents. Required. |
| `context`, `namespace` | Where the pods go. Unset, what the kubeconfig has current when a slot is made. |
| `kubeconfig` | Another client configuration than the daemon user's, an absolute path. |
| `service_account` | The pods' service account, whose token they then get. Unset, they get no token. |
| `image_pull_secrets` | A list of the namespace's secrets for the registry. |
| `pull` | `missing`, `always` or `never`; Kubernetes' own rule unless set. |
| `node_selector`, `tolerations` | As in a pod's specification: an object of labels, a list of `{"key", "operator", "value", "effect"}`. |
| `cpus`, `memory`, `storage` | What a slot requests, such as `500m`, `4Gi` and `20Gi`. `storage` is the node's disk, which holds the checkout. |
| `cpus_limit`, `memory_limit`, `storage_limit` | What it may use at most. A pod over its storage limit is evicted. |
| `runtime_class` | The pods' runtime class, such as one of gVisor or Kata. |
| `kubectl` | The client, on the daemon's PATH unless set. |

Lists and objects are given as JSON: `--set
'tolerations=[{"key":"agents","operator":"Exists"}]'`.

A slot lasts for one claim: the driver declares neither `stop` nor
`persistent`, so release deletes the pod, and every claim gets a new one.
Every command names the context and the namespace, and a slot keeps those it
was made in, whatever becomes current later.

The pod, `wi-SLOT`, only idles; everything runs in it with `kubectl exec`.
It is never restarted, runs as the image's user without Linux capabilities
or privilege escalation, and has one volume, an `emptyDir` at `/wi`, which
holds the checkout. Its containers share their process namespace, so that
the pod's own process 1 reaps what ended agents leave: the slot sees the
processes of any container an admission webhook adds. Its label `wi/owner`, a hash, finds the pods of an
installation; wi's own labels are in its annotations. The driver deletes
only pods that carry its installation's marks.

Commands and their variables, secrets included, cross on the client's
standard input. They are in no manifest, annotation or command line.

Making a slot waits at most 10 minutes for the pod to run, 3 for a node to
take it, and 20 seconds while an image cannot be pulled. It then fails with
what Kubernetes says, such as `ErrImagePull` or `Insufficient cpu`, and
deletes the pod. A create over a quota fails at once.

The account of the context needs, in the namespace:

| Resource | Verbs |
| --- | --- |
| `pods` | `create`, `get`, `list`, `delete` |
| `pods/exec` | `create`, `get` |
| `events` | `list`; optional, for the reason a pod does not start |

Limits:

- A pod may be evicted, preempted or deleted at any time, with the work that
  was not exported: see [Lost slots](#lost-slots). Request the `storage` a
  checkout needs: on a node short of disk, pods that use more than they
  requested are evicted first. A `storage_limit` protects the node, not the
  slot.
- Set `context` and `namespace`. `wi placement collect` looks for orphaned
  pods only where the profile points now.
- A namespace that enforces the `restricted` Pod Security level refuses the
  pod: the driver does not set `runAsNonRoot`. `baseline` accepts it.
- A pod on a node the cluster cannot reach stays `Terminating`. Release then
  fails after 90 seconds, and the pod remains for collection.
- The pod's network is the cluster's: `NetworkPolicy` is yours to set.
- `kubectl` sends a terminal's size just after the process starts, as a
  resize: a program that reads it only once, at its start, may find none.
- wi mounts nothing, so an account's login file is not shared with the slot.

## Slot terminals

A terminal in a slot is a terminal exec through its driver, so it works the
same for a sandbox, a container and a VM. `wi workspace shell [ITEM]` opens
the slot's login shell in the checkout from any terminal on the daemon's
host; the API's `OpenTerminal` and `WriteTerminal` carry its bytes and size
changes for other clients, such as the Terminal tab of `wi web`'s code panel.
A slot that does not enclose its processes, such as a host worktree, gets
the user's own login shell on the host, in the checkout, with the daemon's
environment less wi's variables. A terminal needs write on the item, has no
wi credential, and only the client that opened it may type into it. The
isolation rule on write keeps a sandboxed agent from opening a host shell.

## Protocol

The public contract is `slotdriver/protocol`, package `slotprotocol`, version
3. wi and a driver need not be of the same build: a driver answers `describe`
whatever version the request has, listing the versions it speaks
(`protocols`; the version of the response when it lists none), and wi sends
everything else in the newest version both speak. A request in a version the
driver does not speak is refused. Additions a driver may ignore come without a
new version. Invoke an executable as
`COMMAND... OPERATION`. Control operations receive one bounded JSON request
on stdin and return one bounded JSON response on stdout. Both carry the
protocol version; diagnostics go to stderr.

A description also lists the driver's `settings`: for each its name, type
(`string`, `integer`, `boolean`, `list`, `map`), what it is for, whether it is
required, the values allowed when they are few, and whether it is a `secret`.
`wi placement profile` reads values by these types; the driver still
validates. A secret setting takes the name of a secret of the daemon's
(`--set-secret api_key=NAME`, in the API `{"$secret": "NAME"}`), never a
value. The profile and each claim keep the name. On every call the daemon
takes the setting out of the configuration it sends, and gives the value in
the driver's environment as `WI_SETTING_API_KEY`
(`slotprotocol.SecretValue("api_key")`). A secret that is not set fails the
call. Changing a profile whose driver is given a secret is the installation
admin's.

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

`stop` ends every process running in the slot, those its execs left in the
background included, and keeps the slot's files; exec is refused until
`start`. A driver that cannot do that must not declare the `stop` capability:
wi reuses a slot for another item only when its driver declares both `stop`
and `persistent`, and stops it before the next claim takes it.

A driver that reaches its slots through a command-line client
(`docker`, `apple`, `ssh`, `kubernetes`) gets its exec from `posixslot.Exec`, in the public package `slotdriver/posixslot`: the record of
the process ID, cancellation, stopping descendants and terminal resizing. The
driver supplies the client's command, how to run one of wi's own scripts, and
how to tell its client's failures from the process's exit status. For a
client that has no option for variables or a working directory, the script
and the variables are sent ahead, on stdin or, with a terminal, in a file
that removes itself; no value appears on a command line either way. For a
client whose exit status does not tell the process's from a failure of its
own (`kubectl`), the slot reports the process's status itself, and a client
that ends without it has failed.

An exec request may carry `grants`: host paths with an access (`read`,
`write`, `connect`, `listen`, `execute`), at most 64, absolute and clean,
never `/`. Enclosing drivers add them to the exec's policy; drivers that
enclose nothing ignore them. `terminals` says the process makes
pseudo-terminals (a TUI agent's private tmux); an enclosing driver allows
them only then.

A description declares platform-independent capabilities and isolation,
and wi follows those alone. Capabilities include mounts, sockets, stopping (as above),
persistence and terminal allocation. Platform OS and architecture come from
create, and an optional `address`, which says where the slot is: a
container's name, the SSH host, a pod's namespace and name. `wi show` and the
web app show it beside the driver.

Use `slotdriver/slotdrivertest.Run` against a driver executable. The host and
directory implementations run this same kit. Tests cover lifecycle
idempotency, owner-scoped listing, `describe` answered and the rest refused in an unknown protocol version,
stream and exit-status preservation, a 256 KiB environment and the request
descriptor not reaching the process, capability behavior, stopping
descendants after the foreground process, cancellation, and, for a driver that
declares `stop`, that a stop ends what an exec left running and keeps the
slot's files. Driver-specific tests also cover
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

A profile's `pool_limit` (`--pool-limit N`) bounds the slots it keeps at
once, running and stopped, across repositories. A claim beyond it is refused
until another item's slot is released; 0, the default, sets no limit. The
built-in host profile takes none. Its `warm_limit` (`--warm-limit N`, default
4) bounds only the released slots kept warm per repository, and never refuses
a claim; see [Warm limit](#warm-limit).

### A full host disk

The daemon watches the free space of the filesystems holding wi's data and
state directories and the home directory, where slot drivers keep their
storage by default (Apple container's and colima's VM disks, Docker
Desktop's). A filesystem is nearly full under 5% of its size free, but never
more than 10 GB: 5 GB on a 100 GB disk, 10 GB on a large one. It checks
every minute and whenever a claim, release or slot operation fails, and
logs once when a filesystem becomes nearly full and once when it recovers.

While one is nearly full:

- `wi daemon doctor` reports a failed `disk PATH` check, and `wi daemon
  status` (`GetHealth`) reports the daemon unhealthy with the problem;
- a claim, release or slot operation that fails says so first: `the host
  disk is nearly full (3.0 GB free of 460 GB on the filesystem of …); …`.

Whatever the free space, a slot operation that fails because a filesystem
is full (`ENOSPC`, "no space left on device") or read-only (`EROFS`,
"read-only file system") is reported naming the slot and the likely cause:
a VM's or container's filesystem goes read-only after write errors, so free
space on the host, then destroy the slot (`wi workspace release --destroy`);
the next claim of a warm slot so broken destroys it on its own.

A profile that unclaimed open items name cannot be removed; the refusal names
them. Claimed items keep their pinned settings, and closed items do not hold
a profile back: reopening one whose profile is gone fails with "not found".
Removal and item creation are separate transactions, so an item created
while its profile is removed can still name it, and fails the same way at
its claim.

`doctor` and `collect` are daemon jobs. Doctor requires write on its placement
profile and checks a throwaway slot, then destroys it even after cancellation.
The job reports structured checks and bounded logs. Additional `--command`
arguments check command availability; they are not shell code. A completed
check can have `ok = false`; the CLI reports that as failure. Profile readers
may observe doctor jobs, and profile writers may cancel them.

Collect requires installation administration. It lists driver resources
before rereading claims, preserves every reservation (reading the claims
again under the slot's repository's slot-assignment lock just before each
destroy and marking the slot as being collected, so a claim reserving that
slot ID is refused until the destroy ends), skips active doctor slots, and never collects another installation's resources. Sources are
remembered transactionally before create, so profile deletion or a forced
close cannot hide an orphan. Source history is bounded to 1024 distinct
configurations; hitting that bound refuses new source registration rather
than forgetting collection information. A source that can no longer be invoked
or listed, such as a driver removed from the configuration, is skipped with a
warning and its slots are left alone.

A normal close fails if driver cleanup fails, and the claim stays in state
`destroying`: it runs no more commands, and a later close or release checks
the host worktree again and retries only the destroy. Forced close of a clean
worktree may clear the claim and report a warning, leaving the driver
resource for collection. A dirty worktree is still refused (a clone is not:
see [Clone mode](#clone-mode)).

## Setup

Bundled setup and files plugins use slot `Exec` and `Put`. Repository
configuration still comes from the integration branch in the owned store.
Repository files are read from host-owned storage and uploaded through `Put`.
`WI_FILES` points at a private staging directory inside the slot. It is
excluded from capture and commits before upload and cleaned with a bounded,
non-cancelled cleanup context. An interrupted staging directory stays
excluded. `Put` fences the claim and rejects path escape, symlink traversal,
Git metadata, unsupported modes and oversized uploads. Plugin subjects
(`CheckoutPath`, `BoundaryPath`) are host paths, empty for a clone, and an
operator's plugin executable stays trusted code.

## Limitations

- Reuse is for items trusted alike: a warm slot's home directory and caches
  carry over (see [Slot reuse](#slot-reuse)).
- An enclosed slot (sandbox, container or VM) cannot share a worktree; it
  holds a clone.
- `bwrap` cannot filter ports, ends what a command left running in the
  background when the command ends, and binds a
  `write` path only if it exists when the exec starts.
- Seatbelt cannot refuse a directory that holds links being renamed into a
  path an exec may write; wi's no-follow readers cover that case. bwrap
  cannot express the link rules at all.
- A TUI agent's private tmux can open terminals created after its exec
  started (see the limits of `process` isolation).
- Checkout Git commands through a slot refuse a `-C` directory other than
  the slot root.
