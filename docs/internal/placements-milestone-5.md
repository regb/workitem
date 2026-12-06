# Placements milestone 5: the process sandbox

Two slot drivers built into the daemon, `seatbelt` (macOS, `sandbox-exec`)
and `bwrap` (Linux, bubblewrap), run every process of a clone slot on the
daemon's host under a deny-by-default policy. They are the first drivers to
report isolation `process`. Agents run in them headless or, in TUI mode, in a
private tmux inside the slot. See
[Slot drivers](../slot-drivers.md#process-sandboxes) for the user-facing
summary. Design inputs: the milestone design (DESIGN.md on the placements
item) and the spike at `6428bba`.

## What was built

### The drivers (`internal/slotdrivers/sandbox`)

- A slot is a directory laid out by the directory driver's lifecycle:
  `DIR/SLOT/root` holds the clone (`checkout`), a private `home` and `tmp`;
  `DIR/SLOT/sandbox` holds the driver's state: `meta.json` (the PATH and
  executables resolved at create) and `bin`, links to every allowed
  executable, first on the slot's PATH. Create refuses mounts; home files
  are linked in with `O_NOFOLLOW` helpers under a lock.
- Executables are resolved once per slot: the defaults (shells, Git, base
  tools) and the profile's `executables`, each with its closure: Mach-O or
  ELF libraries, script interpreters, the whole Nix closure for store paths
  (`nix-store --query --requisites`), and the symbolic links it was named
  through. wi grants its own executable, the agent driver, the agent
  profile's `executable` and an absolute Git per exec.
- One `Policy` per exec, rendered as an SBPL profile (`SeatbeltProfile`) or
  bwrap arguments (`BwrapArgs`). Paths are symlink-resolved, a missing path
  through its parent; the links a granted path is named through may be
  followed. Broad paths (`/`, `/Users`, a home directory) are refused in
  settings.
- Exec: the request's grants (protocol `Grant`, additive), the network rule
  (`https` default, `outbound`, `none`), pseudo-terminals for TUI, the
  terminals that already exist denied. Regular-file stdio is replaced by
  pipes (Seatbelt checks inherited regular-file descriptors like an open).
  A process group per exec unless it keeps a terminal; TERM then KILL.
- The conformance kit runs against Seatbelt on the real kernel.

### Wiring

- `placement.Registry`: the built-in for the platform is listed, offered
  natively (no subprocess) and accepted for kind `sandbox`, sockets, clone
  mode, reuse none, isolation up to `process`. A `[slot_drivers]` entry of
  the same name replaces it. Placement sources may now omit the command (a
  built-in driver).
- `WorkspaceClaim.Enclosed`: kind `sandbox`. For an enclosed claim:
  - exec environment: only `WI_*`, the caller's explicit names (repository
    variables), `pass_environment`, `TERM`, `COLORTERM`
    (`EnclosedEnvironment`);
  - agent grants: its runtime socket directory (listen), credential (read),
    conversation and log (write), the public API socket (connect)
    (`agentGrants`); `WI_API_SOCKET` and `WI_SLOT_ISOLATION` are set;
  - TUI agents run in a private tmux (`tmux -S RUNTIME_DIR/tmux-*.sock`,
    status and prefix off), and the item's terminal attaches to it through
    `wi internal-slot-shell`; a terminal opened on the item runs the slot's
    login shell with no credential;
  - `RunCommand` grants the command credential and the API socket;
    `RunCommandAsMe` is refused (it would carry the operator's authority
    into the slot);
  - the clone is trusted for agents (the slot cannot reach the user's
    project configuration); Claude gets a private `CLAUDE_CONFIG_DIR` in the
    slot home, seeded with onboarding done, the checkout trusted, the
    dangerous-mode prompt skipped, and `CLAUDE_CODE_TMPDIR` in the slot.
- Export budget (`internal/git/export_budget.go`): accepted export packs
  count against 2 GiB per item per 24 hours, recorded in the store
  (`wi/export-usage/ITEM.json`); a damaged record counts as spent. Checked
  before the quarantine moves in, so a refused export leaves nothing.
- Placement doctor: the driver line states the isolation; for an isolating
  driver an `isolation` check reads the data root and the operator
  credential from the slot and must fail; the file helper runs with its
  execute grant.
- CLI help of `wi placement` describes the sandboxes.

## Tests

- `internal/slotdrivers/sandbox`: settings validation, profile and bwrap
  rendering, closure and symlink chains, grants through links; on macOS the
  conformance kit, enclosure (`TestSeatbeltEnclosesTheSlot`) and grants of
  sockets and executables, all on the real kernel.
- `internal/daemonapi/api_sandbox_test.go` (skipped, marked `REAL SANDBOX`,
  where Seatbelt is unavailable):
  - `TestSandboxedItemReachesOnlyItsOwn`, the hostile test: two sandboxed
    items with running agents. From A's slot, through a command it runs and
    through its agent, a probe (`internal/apitest/probe`) is refused the
    operator credential, B's runtime credential, a `.run-*` command
    credential, the coordinator socket, a tmux socket in the user's tmux
    directory, `~/.claude` (file and listing) and `~/.pi`, the store (read
    and write), B's slot (listing and write) and `wi.db`; it reaches its own
    checkout and calls the API as itself.
  - `TestSandboxedItemCannotDelegateOutOfItsSandbox`: with write granted on
    `local`, a sandboxed item's delegation onto it is refused; onto the
    sandbox profile it is accepted.
  - `TestSandboxedSlotFailingExport`: from inside the slot, an unreadable
    file and then a failing required clean filter make the export fail
    midway; no private index stays, and a behaving slot exports again.
  - `TestPlacementDoctorChecksSandbox`.
- `internal/git/export_budget_test.go`: the same 4 MiB tree exported again
  and again is accepted until the budget, then refused with the store
  unchanged; a later claim shares the budget, another item has its own, the
  window ends, a damaged record spends it, item names cannot escape.
- Unit tests for `EnclosedEnvironment`, `enclosedExecutables`,
  `agentGrants`, `profileExecutable`, Claude's enclosed setup, and the
  registry's acceptance and refusal of sandbox profiles.
- The fake driver runs `run command X` with its agent's environment, so a
  test can act as the agent inside a sandbox.

The hostile cases of milestone 4 (unbounded Git output, a head the slot did
not export, a failing export) stay on the directory driver, where a test
can replace the slot's Git: in a sandbox the slot's Git is the host's, read
only, granted by path, and the slot cannot replace it. The exchange code
they exercise is the same for both drivers.

## Hand checks (2026-12-06, macOS 27, arm64)

In a private `wi-smoke` install (own HOME and XDG roots; never the live
daemon), with a profile on `seatbelt`, clone, isolation `process`, network
`https`, `executables` claude, pi and tmux, the Claude and Pi logins linked
through `home`, Pi's `auth.json` and its lock in `write`, the CA file in
`read` and `NIX_SSL_CERT_FILE` in `pass_environment`:

- `wi placement doctor`: every check passed, `isolation` included.
- Real Claude Code (2.1.336) and real Pi (1.7.0, from Nix, model
  `gpt-6.2-sol`), each on its own item created with `wi new --prompt`,
  headless and then TUI: each read `calc.py`, changed `return a - b` to
  `return a + b`, and answered with the line. `wi review checkpoint`
  exported the change and `wi review diff` showed it. In TUI mode both ran
  in the private tmux; the item's tmux session showed their screens.

Found and fixed during the hand checks: agent executables named through
symbolic links (`~/.local/bin/claude`, a Nix profile's `bin/pi`), a CA file
reached through Nix's `/etc/static` links, the root's links into
`/private`, and Claude's dangerous-mode prompt in a fresh configuration.
Once, Pi in TUI mode refused its first prompt ("control channel is not
active") and went idle; it did not recur in the next run. It looks like a
startup race, not a sandbox denial, and is left to watch.

## Decisions

- Built into the daemon, not external executables: the policy is built per
  exec from wi's grants, and a sandbox that wi cannot verify the code of
  would undermine the isolation it reports.
- Grants by exact path, from wi, per exec; the profile adds operator paths.
  The protocol stays version 3: `grants` is additive and ignored by drivers
  that enclose nothing.
- The slot's executables are an enumerated set resolved at create and fixed
  for the slot's life; the slot's own files do not run unless `exec_slot`.
- `/` is readable only as a literal (dyld needs it); the system's libraries
  and configuration are readable. Nothing of `/Users` beyond grants.
- The agent's login is the user's to share, file by file, through `home`;
  Claude's refresh token is read only (the agent may need a fresh login when
  it expires), Pi's file is shared read-write.
- Network `https` by default: DNS and outbound TCP 443, localhost denied.
- Export budget per item, durable in the store, rather than per claim or in
  memory.

## Deferred

- Verifying `bwrap` on Linux. Known limits there: a write path that does not
  exist yet cannot be bound; the network rule cannot filter ports.
- Terminals created after an exec's policy was made are not denied to a
  TUI agent's private tmux (Seatbelt matches `/dev/ttys*` by pattern); see
  the review fixes below. The real fix is for the host to allocate the
  terminal and pass it in.
- Scripts started through `env` need their interpreter in `executables`.
- A `wi workspace shell` command; terminals are reached through the item's
  tmux session.
- Shared-worktree sandboxes, relayed transports, slot reuse.
- Extending `cmd/wi/e2e_test.go` with a sandbox: the daemon-level tests
  already drive the real API end to end with real Seatbelt.

## Review fixes (2026-12-06)

The placements item reviewed the milestone by probing a Seatbelt slot
from inside (item 01M96MX5YNB00C9ZDFA5SH9JK5 holds the review). What was
fixed, and decided:

1. **Links in the host paths a slot may write.** A sandboxed process could
   turn its runtime log, or anything in its conversation directory, into a
   link to a host file, which trusted code then read (history, through the
   API) or appended to (a log). Fixed at every layer:
   - `internal/nofollow` opens such paths one component at a time from a
     directory the slot cannot replace (`openat` with `O_NOFOLLOW`), and
     checks the descriptor, not a prior `Lstat`: a regular file of this user
     with one link. `O_TRUNC` applies only after the check; a FIFO cannot
     block the open. Every host-side reader and writer of conversations
     uses it (Claude's transcript, history, subagents, observation and
     fork; Pi's history, observation, session entries, CWD and fork;
     Antigravity's journal; the coordinator's importer, which also refuses
     a file other than the one it stat'ed), and every runtime log open
     (`agent.ExecLauncher`, Claude, Pi). Forks write and publish through
     one directory descriptor (`linkat`).
   - Runtime sockets are dialed (`driverprotocol.DialRuntimeSocket`) only
     when they are sockets of this user, not links, in a directory that is
     not a link, and once connected only if the peer bound them in that
     same directory (`getpeername`), which a link swapped in after the
     checks cannot fake.
   - wi's own grants are granted as named: only the directories above a
     granted path are resolved, and a link at the path itself is refused.
     Before, a slot that replaced its conversation or socket directory with
     a link was granted the link's target on its next exec. A socket
     directory left as a link is removed and recreated at the next start.
   - Seatbelt refuses symbolic links created or renamed into the host paths
     an exec may write, and hard links there. A directory holding links
     can still be renamed into a granted directory; the readers above
     handle that case, and bwrap cannot express the rule at all.
   - The hostile test `TestSandboxedItemCannotLeadTheHostThroughLinks`
     plants links from inside (refused), swaps in a directory holding one
     (the history is refused, the importer skips it), then plants links
     from outside as a sandbox without the rule could (log and socket
     directory) and restarts the agent: no host file changes, the
     restarted agent reaches no more. It fails with a plain `os.Open` in
     Pi's reader.
2. **Terminals.** Exec requests carry `terminals` (protocol 3, additive);
   only a TUI agent's private tmux sets it, and the sandbox allows
   pseudo-terminals only then (and while the profile's `terminals` is not
   false). Headless agents, commands and the slot's shell get no terminal
   rule. The private tmux can still open terminals created later: a
   documented limit of `process` isolation with a TUI.
3. **`https`** is documented as anything on port 443 anywhere but this
   host, and as an exfiltration path together with an agent's login.
4. **Agents' logins** are documented: the isolation protects the host, not
   the agent's own login from what it runs; Pi's `auth.json` in `write` can
   be changed or replaced (not linked) from the slot.
5. **Enclosed** is now every slot unless it says otherwise: only a `host`
   kind slot declaring no isolation is not enclosed, so a container, VM or
   remote kind is enclosed without being named.
6. **Profile settings.** `read`, `write` and `home` refuse the home
   directory, directories directly in it, its secret directories (`.ssh`,
   `.gnupg`, `.aws`, `.kube`, `.docker`, `Library/Keychains`) and wi's
   data, configuration, state, cache and runtime roots (and the `/tmp`
   socket fallback), as named and through links. Changing a sandbox
   profile, or turning one into a sandbox, is the installation admin's,
   as creating one was. Both, because a denylist cannot know every secret
   and `executables` accepts any program: the admin check is the guard,
   the refusals catch mistakes. Stored profiles that now fail validation
   fail at their next claim rather than being rewritten.
7. **Repository files** are documented, and the doctor of an enclosing
   profile adds a non-required "repository files" check naming the
   repositories that default to it and have such files.
8. **Slot Git output** is bounded at 4 MiB per command, 64 MiB for
   `ls-files`, `status`, `diff` and `ls-tree`.
9. **bwrap** stays offered, but `Registry.Unverified` marks it, and a
   profile on it claiming `process` isolation is saved only once the
   placement doctor's checks pass on this host. The isolation check also
   tries the user's home directory and a write to the data root.
10. **Pi's refused first prompt.** Starting an item waited for the runtime
    to be started (a driver's Ready) and for it to look idle, then sent the
    startup message. A driver may report itself started before its agent
    listens (Pi replies Ready before Pi runs; its TUI bridge opens the
    control socket at `session_start`), and an idle observation can come
    before the socket; the message was then refused with "control channel
    is not active" and lost. The start now waits, within its bound, until
    the agent takes prompts (control socket and prompt support).
    `TestStartupMessageWaitsForALateControlSocket` reproduces the refusal
    with a fake driver that is ready and idle before it listens. Not
    reproduced with real Pi: which observation made it look idle in the
    hand check is not known. Pi's bridge also now replaces its sockets in
    place (bound under a private name and renamed) instead of unlinking and
    binding again at each session start.

## Protected documentation

Not edited (nor in the review fixes). AGENTS.md's workspace model ("Managed slots are reusable
wi-owned worktrees") and README and the wi skill, which describe checkouts as
host worktrees, do not cover sandboxed clone slots, nor the fact that an
agent in a sandbox is isolated from its user's files (AGENTS.md says an
agent's credential "is not isolation from an unsandboxed agent"; it is
accurate, but says nothing yet of sandboxed ones). These need an explicitly
authorized update.
