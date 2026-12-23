`wi` is a CLI for short-lived development tasks, built on Git, Pi, and tmux.

## Task scope

Each work item should have one bounded objective and a clear completion condition. Review, integrate where appropriate, and close it when done. File unrelated work as a new item rather than turning an item or its conversation into a permanent project workspace.

Short-lived work has a durable record: restarting an agent, releasing a worktree, or closing the item does not erase its description, conversation, or history.

## Core model

- A work item owns a stable ID, title, description, lifecycle, labels, deep-work classification, repository reference, checkout specification, primary conversation identity, an owner (a user, or the item whose agent delegated it), and optional agent settings that override its profile's driver configuration (model, reasoning) for every runtime of its conversation.
- Repositories are explicitly registered independent bare Git stores. Items retain the repository ID and immutable created-from commit. External onboarding checkouts are not operational dependencies.
- IDs and branch specifications are immutable. Active slugs stay fixed until close clears them (a closed item stays selectable by the slug it had); reopening allocates a new slug without renaming the branch. Titles and descriptions remain editable without implicit prompts.
- Drivers validate merged profile config through stateless `config.validate` before new runtime startup. Plain backlog capture is driver-independent; existing owners are not reconfigured.
- Lifecycle is `backlog|active|closed` and describes resources only; closing records a resolution (`completed|abandoned|superseded`). Typed blockers (`time|item|external|usage`) are durable intent on backlog or active items; the coordinator clears time and item blockers, the daemon sets and clears usage blockers around a provider's usage limit, external ones are cleared explicitly. A blocker may carry a follow-up message, sent to the agent once the item no longer waits. Deep work is a capacity-controlled classification, not a label.
- A workspace is a generation-fenced checkout claim, made through a slot of the item's placement: a placement profile pins a slot driver, its isolation and its checkout mode on the claim. The built-in `local` placement uses host worktree slots, reusable wi-owned worktrees whose release preserves the branch and warm slot; other drivers (the `directory` test driver, the `seatbelt` and `bwrap` process sandboxes, the `docker` and `apple` container drivers, the `kubernetes` pod driver, the `ssh` remote machine driver) hold a `clone` checkout with no remote, exchanged with the store only as checked bundles into quarantine refs. A slot that shares no sockets with the host (a container, a pod, a VM, a remote machine) is relayed: wi runs its own build in the slot as a slot agent over the driver's exec, which carries the agent's sockets, the daemon's API and its conversation back to the host. Everything that reads or changes a checkout goes through the slot interface. A workspace is not an agent process or terminal.
- An agent profile may name a provider account (`claude/second`): which subscription pays, any number per provider. Its provider names who bills (`claude`, `chatgpt` for Codex and Pi, `openai-api`, ...), never the harness. An account holds one credential per placement profile and harness (the driver's native login, a kept login, a token, or a host config directory), so profiles do not multiply by placement, and harnesses sharing a subscription share its quota: usage limits block per account. Secret values (tokens, keys) are the installation admin's, kept by the daemon outside its database and never returned; records hold only their names, and values reach only the agent's environment as its runtime starts.
- Environments set the variables of an item's agent, setup, commands and terminals, from least to most specific: its placement profile's, its repository's default, and the named environment of the repository it was given (`wi env`). Secrets are bound by name. An agent gives a named environment only with write on it.
- Token usage is counted by the daemon from the token counts harnesses record in their native conversations, as it indexes them; it keeps only hourly sums by item, model, account, harness and profiles, and prices them from a table people edit (subscriptions as estimates at API prices). `wi usage rebuild` recounts from the files.
- Each item has at most one durable primary conversation and one active runtime owner. Successive runtimes may resume the conversation; drivers own its native format and content.
- TUI runtimes use tmux. Headless runtimes must remain tmux-independent. Terminal metadata is rebuildable access information, not item or conversation identity.
- Runtimes expose channels: observe (always), control (`structured`, or `emulated` keystrokes), and terminal (a native TUI in tmux). Drivers report them per runtime instance. One controller lease per item, kept in coordinator memory, decides which client may send input; any number of clients observe. Taking control may abort a turn and replace the runtime with one that has the channel the new controller needs.
- Agent status `busy|idle|problem` and worktree status `absent|clean|changed|problem` are separate observations. Attention state is core: activity facts, unread, needs-attention, defer, and ranking knobs (priority, pinned, snoozed-until). The built-in ranking is `ListItems` in attention order: waiting items (with an open blocker) stay out of the queue unless they have an unread response. Clients may rank differently from the same state. Attention never chooses an access mechanism.
- One daemon per data root runs every operation and owns all adapters (Git, tmux, processes, direnv, plugins, drivers). It serves the public API `wi.core.v1` (protobuf in `proto/`, served with Connect: Connect JSON, gRPC and gRPC-Web on its unix socket). Its coordinator owns structured writes, revisions, compact append-only events, and projections in the private bbolt `wi.db`. Descriptions and native conversations remain canonical filesystem content outside that database.
- Clients (the CLI and other tools) use only the API through generated clients. They never run use cases or adapters, nor read wi's storage. Client-side only: argument parsing and selector resolution (with `ResolveItem`), default labels and label filters from config and environment (sent explicitly), contextual Git bases resolved read-only in the caller's own checkout, reading files and stdin (sent as content), the editor, fzf selection, attaching to tmux with the terminal target the daemon reports, rendering and exit codes, daemon start/stop, and plugin commands.
- The API has two levels, like Git. Plumbing is the domain services' small operations (item state, claim, commit and release of checkouts, start and stop of agents); porcelain is `LifecycleService` (create and start, start, shelve, close, reopen), each documented as the plumbing it performs. Plumbing enforces lifecycle invariants atomically, so no order of calls leaves an unsafe state. Fencing tokens (`expected_revision`, `expected_generation`, claim generations, plan tokens) fail stale requests with `ABORTED`; `FAILED_PRECONDITION` means the state does not allow the operation. Creation and messages take idempotency keys.
- Review records (revisions, threads, rounds, merges), prompt templates (Markdown with frontmatter and declared inputs, global or per repository, edited only by people) and schedules (cron or one-off, each naming a template or holding an inline one, that start ordinary items) are coordinator records. Git keeps only immutable revision snapshots under private create-only refs.
- Operations that can outlive a request run as daemon-owned jobs, with progress and cancellation. Job summaries persist; a job unfinished when the daemon stops ends as failed (interrupted) and stays queryable.
- The API speaks of agents: a durable conversation that is running or not, started, stopped and restarted, with a generation that changes on each start. Runtimes are the daemon's internal implementation of a running agent.
- Observations can become stale and must not replace durable intent. Runtime and terminal caches are rebuildable. Logs live under XDG state; sockets under XDG runtime.
- Every API call presents a credential, which alone says who the caller is: the operator's (a file in the data root), `wi web`'s (which may name the user it acts for), or an item's, minted per agent runtime and valid until that runtime stops or is replaced, or for one Run command and revoked when it ends. A call without a valid one fails with `UNAUTHENTICATED`, and an agent never falls back to the operator's; `GetInfo` reports the resolved principal. This identifies well-behaved agents; it is not isolation from an unsandboxed agent, which can read its user's files. An agent in a placement with `process` isolation runs in a sandbox that denies by default: it reaches its own checkout, its credential and runtime sockets, the files and executables its profile grants, and the network its profile allows, not its user's other files or wi's state.
- Access is one level per entry on a ladder: view, message, write (work in the workspace and move its branch; on a bare branch, merge into it), control (edit the record, drive the agent), manage (close, reopen, grant). An entry's target is an item, a repository, a repository branch, a repository's named environment, an agent profile, a placement profile, or every item (optionally within one repository). The owner of an item, and every owner above it, holds manage, people included: they pass checks through ownership, or as repository or installation admin (the operator), not by exemption. An item's agent holds write on its own item, so it does not govern itself, and manage on the items it delegated. To its delegations it is what a person is to their items: they start apart, and its agent grants, lists and revokes access among them, on them or, up to message, on its own item; it is noticed of their refusals, and its grants end when the items they join close. An item's agent may also message the item that delegated it; on other items, what access entries grant. Agents start with no entries, and none has write on an integration branch unless granted. An item's agent holds write on its own item's repository (see it, file items in it, sync it) and nothing on others: seeing, reading or filing work in another repository takes a person's grant, and repository lists show an agent only what it may view. Merging A into a target needs write on the target, and on A being its own agent, A's outstanding merge request for that revision and target, or write on A: an item's agent asks with a merge request and its owner merges. Merges integrate in the store, never in a checkout. Every procedure is classified in `internal/daemonapi/access.go`, and described in `internal/daemonapi/procedures.go` (the item and repository its request names, and its lock); deleting items, owner changes, access beyond an agent's delegations, repositories, profiles, schedules and shutdown are a person's. Items an agent creates are delegated to its item, whose agent gets notices of what they need; a person can give any item another owner. Recorded actions name their actor, the user it acted for, and their cause. An item's owner is its agent's user: the owner's messages arrive as typed, whether a person or the delegating item's agent sent them. Anyone else's reaches the agent in a daemon-written envelope naming its sender: another item's agent, or a person writing directly to an item another item owns.
- Driver-owned runtime control sockets accept prompt, steer, follow-up, abort, shutdown, set (live model/reasoning) and answer (the agent's pending question) commands. Host-owned event sockets validate owner identity and relay compact semantic facts, never unrestricted native content.
- A partial outcome retains a successful durable step when a later resource operation fails. Report it rather than silently rolling it back.

## Code map

- `proto/wi/core/v1/`, `gen/wi/core/v1/`: the API contract and its generated Go messages and Connect clients/handlers. Regenerate with `scripts/generate-api` (see `docs/api-generation.md`); never edit `gen/` by hand.
- `internal/apitransport/`, `internal/socketpeer/`, `internal/credential/`: the Connect transport over unix sockets, socket peer checks, and caller credentials. `internal/daemonapi/`: the API handlers. `internal/daemonapp/`: daemon-side composition of application policy, drivers, plugins and adapters.
- `cmd/wi/`, `internal/cli/`: entrypoint, command parsing, client-side input, rendering, and generated-client calls. `internal/apiview/`: conversions from API messages to presentation types.
- `internal/app/`: use cases hosted by the daemon: service composition, cross-cutting `usecase_*.go`, merge integration, shared `contract/`, and read composition in `view/`.
- `internal/app/core/`: separate `item/`, `workspace/`, `primaryagent/`, `attention/`, and `review/` policy. Preserve these dependency boundaries.
- `internal/coordinator/`: daemon, sole structured-state writer, bbolt events/projections, repository registry, and native-content indexing.
- `internal/model/`, `internal/store/`: record types and filesystem access. Live structured state belongs to the coordinator; drivers own native conversations.
- `agentdriver/`, `internal/agent/`, `internal/agentdriver/`, `skills/`: public driver contracts, runtime support, process host/clients, bundled Pi and Claude implementations, and embedded skills.
- `slotdriver/`, `internal/slotdriver/`, `internal/slotdrivers/`, `internal/placement/`: the public slot driver protocol, its client, the bundled drivers (host, directory, sandboxes, containers) and the driver registry. `internal/slotagent/`, `internal/slotchannel/`: the relayed transport's slot agent and channel.
- `internal/git/`, `internal/tmux/`, `internal/direnv/`, `internal/process/`: system adapters. `internal/plugin/`, `internal/plugins/`: the plugin host and bundled native plugins (direnv, setup, files). `internal/usage/`: subscription usage providers. `internal/pricing/`: model prices for token usage. `internal/app/adapter/tmux/` separates terminal operations from interactive navigation.
- Support and tooling: configuration/path/locking/ranking/version/test helpers under `internal/`; install/release and popup helpers in `scripts/`.

## Architectural constraints

- Keep durable-item primitives independent of workspace, agent, attention, and tmux operations.
- Workspace primitives must not create terminal sessions or agent conversations.
- Primary-agent core must not conceptually depend on tmux; only TUI composition may require it.
- Attention may rank observations but must not choose or enter an access mechanism.
- Low-level terminal operations must not select work or create an agent.
- Cross-cutting use cases may compose core areas and adapters. Lower layers must not invoke use cases.
- Preserve deliberate partial outcomes: for example, if creation or a lifecycle transition succeeds but later materialization fails, retain and report the durable result.
- Route structured mutations through the daemon and item locks. Keep compact event history append-only.
- Clients reach wi only through the generated API clients. Do not import use-case, adapter or storage packages from client code, except shared presentation and validation helpers.
- API contract changes go through `proto/`, regeneration and `buf lint`. Within `v1`, change additively by default: new fields and methods, never renumbered or retyped fields. When the right design breaks the contract, the operator may decide to change `v1` and update every client together, with no compatibility fields: removed fields keep their numbers and names `reserved`, nothing reuses them, and affected driver protocol versions are bumped so an old peer is refused rather than misread. Handlers stay thin translations to use cases.
- Never edit or move driver-owned native conversations manually.
- Treat absence of optional resources as normal state where appropriate. Do not emit repetitive warnings for an absent tmux server/session; reserve warnings for actionable inspection failures or inconsistent state.

Package-boundary tests enforce allowed imports. Child packages must not import the parent `internal/app` package.

## Protected documentation and agent instructions

- Do not edit `README.md`, `AGENTS.md`, or skill instruction files such as `skills/wi/SKILL.md` unless the user explicitly asks to change those files. This includes files named `SKILL.md` or `SKILLS.md`.
- A general request to update documentation does not authorize changes to these files. Make ordinary documentation updates under `docs/` instead.
- If a code change makes a protected file inaccurate, report the mismatch and ask before editing it. Do not rewrite, reorganize, or expand these files as incidental cleanup.

## Change workflow

Do not create Git commits unless the user explicitly asks for a commit. Leave completed changes in the working tree for review.

After a successful change that affects the `wi` executable, build it unless the user says not to:

   ```bash
   scripts/install-local
   ```

Run by an item's agent, the script builds into that item's own directory (`$XDG_STATE_HOME/wi/builds/ITEM/bin`) and leaves the shared `wi` and its daemon alone, so agents working in parallel do not replace each other's builds. Try that build by its path with its own HOME and XDG roots. Install for everyone with `scripts/install-local --shared` only when the user asks to deploy: it stops the running daemon, installs, starts the daemon again with the new build, and updates the sandbox copy in `~/.agentbox/tools/bin` when that directory exists. The daemon accepts only agents of its own build, and `wi version` reports when it runs another build than the installed `wi`.

The script records the commit, branch, and whether the checkout was modified; a dirty-build warning is expected before commit. Use `--clean` only when an exact clean-commit build is required.

Running agents keep the build that started them. After a shared install that changes drivers or runtime behavior, restart idle agents with `wi agent runtime stop --item ID` then `wi resume ID --agent-mode tui|headless`.

Documentation-only and test-only changes do not require reinstalling the binary.

## Testing notes

- The full suite should run without requiring a live tmux server or coding-agent process.
- Process-launching test packages use `testutil.RunIsolatedTests` in `TestMain` to isolate HOME, XDG roots, Pi configuration, Git overrides, and Wi/tmux/direnv context. Preserve this guard when adding tests. Go compiler/module caches may be shared; binary installation destinations must remain private.
- CLI subprocess tests must also use explicit isolated environments. Manual development-binary/browser smoke tests need their own HOME and XDG roots; do not run older binaries against the operator's live daemon.
- Test both TUI and headless composition when changing runtime startup or lifecycle behavior.
- CLI `--json` output is the API's JSON (protojson with proto field names): keep it consistent with the contract and preserve documented exit-code distinctions.
- `cmd/wi/e2e_test.go` drives the real binary end to end in an isolated environment with a fake driver; extend it when changing client or daemon behavior.
- A build with a changed daemon protocol cannot stop an older daemon. `scripts/install-local --shared` stops it with the old binary before installing; installing any other way, stop the running daemon with its own binary first, then start the new one.
- For persistence changes, test malformed input, interrupted/rebuildable state, locking, and path-escape safety where relevant.
