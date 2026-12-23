# wi daemon API

The contract is in `proto/wi/core/v1/`, package `wi.core.v1`. The daemon
serves Connect JSON, protobuf, gRPC and gRPC-Web over Unix sockets. The CLI
and web backend use generated clients; use cases and adapters run in the
daemon. Generated Go code is checked in under `gen/wi/core/v1/`.

Run generation from the repository root:

```sh
nix develop
scripts/generate-api
```

Without Nix, use Buf 1.57.2:

```sh
go run github.com/bufbuild/buf/cmd/buf@v1.57.2 build
go run github.com/bufbuild/buf/cmd/buf@v1.57.2 lint
go run github.com/bufbuild/buf/cmd/buf@v1.57.2 generate
git diff --exit-code -- gen/
```

The Go generation tools are pinned in `go.mod`. See
`docs/api-generation.md` for tool setup. The files in the table below live
under `proto/wi/core/v1/`.

## Two levels, like Git

- **Plumbing**: the domain services' small operations, such as changing an
  item's state, claiming, committing or releasing a checkout, starting or
  stopping an agent. The daemon enforces lifecycle invariants here (a closed
  item holds no checkout and no running agent; releasing refuses a dirty
  checkout; stopping refuses a busy agent without force), so no order of
  calls leaves an unsafe state.
- **Porcelain**: `LifecycleService` (create and start, start, shelve, close,
  reopen). Each operation is documented as the plumbing it performs, so a
  client can recompose it differently.

| File | Services |
| --- | --- |
| `common.proto` | Shared enums and messages: states, statuses, agent mode, partial outcomes |
| `items.proto` | `ItemService`: items, lists in the requested order, search, edits, attention state, blockers, notes, attachments, history |
| `lifecycle.proto` | `LifecycleService`: create and start, start, shelve, close, reopen |
| `workspaces.proto` | `WorkspaceService`: claim and setup, commit, release, uncommitted files, file search, reading and saving checkout files |
| `agents.proto` | `AgentService`, `ControlService`: agent state, start, stop, restart, messages, conversation, live content, settings, title suggestions, control leases |
| `repositories.proto` | `RepositoryService`: registration, upstream and sync, integrating an item, settings, checkout setup, files, variables |
| `profiles.proto` | `AgentProfileService`: agent profiles and drivers |
| `token_usage.proto` | `TokenUsageService`: tokens and their cost, model prices, counting again |
| `jobs.proto` | `JobService`: long operations, progress, cancellation |
| `events.proto` | `EventService`: the change feed |
| `system.proto` | `SystemService`: info, health, diagnostics, config, plugin registry, shutdown |
| `views.proto` | `ViewService`: composite reads, such as everything a conversation page shows for an item, at one point in time |

## Conventions

- Exact IDs in requests; clients resolve selectors (`ItemService.ResolveItem` for prefixes, slugs and checkout paths). Client-side policy, such as default labels, label filters or a custom ranking, is applied by the client and sent explicitly.
- Every call presents a credential (`Authorization: Bearer`), which decides who the caller is: the operator, `wi web` acting for the user it names, or an item's agent. There is one socket; Unix peer checks admit only the daemon's user, and a call without a valid credential fails with `UNAUTHENTICATED`. Item credentials are minted per agent runtime, kept as hashes by the coordinator only, and stop working when the runtime stops or is replaced. `GetInfoResponse.caller` reports the resolved principal. It is identity, not isolation: an unsandboxed agent can read the operator's credential file; a sandbox that does not mount it cannot.
- Every recorded action names its origin, from what the daemon verified, never from what a client says: the actor (`user:operator`, or `item:<id>` for an item's agent; `wi` for what the daemon observes or does on its own), the user it acted for, and its cause when it was not a caller's own request (`schedule:<id>`, `follow-up:<id>`). Item events carry them (`ItemEvent.actor`, `for_user`, `cause`); work a call starts as a job keeps its caller's origin. A schedule's run acts as its owner; a follow-up as the user it is sent for.
- A message another item's agent sends (`SendMessage` with an item credential) reaches the receiving agent in an envelope the daemon writes: `<wi-message-MARKER from="item:<id>" title=… relation=owner|delegation|other>`, with a random marker and tag-like text in the body neutralized. Its receipt records the sender and marker; history returns the text without the envelope and `ConversationMessage.sender`. Every agent's appended system prompt says how to read envelopes.
- A delegated item's attention goes to its owning item: when its turn settles or it waits on a question, the daemon sends the owning item's agent a notice from it (`internal/daemonapi/notices.go`), as a follow-up when the owner is busy, starting the owner's agent when it is not running. A closed owner gets none: closing returns its unfinished delegations to its own owner. Delegated items stay out of the user's list and attention queue. A person gives an item another owner with `UpdateItem.owner`; an item's agent cannot. `SendMessageRequest.awaits_reply` (`wi send --wait`) suppresses the notice of the turn the sender already waits on.
- `Wi-Client-Id` is the lease client ID, defaulting to `cli`. `Wi-Client-Kind` selects lease holder presentation, `terminal` or `web`; it does not select authorization or caller kind. Browser tabs use distinct client IDs. There is no `Wi-Endpoint-Access` response header.
- `v1` changes additively by default. When the right design breaks the contract, the operator may decide to change it and update every client together, as the move to ordered message parts did: removed fields stay `reserved` by number and name, and driver protocol versions are bumped so an old peer is refused rather than misread.
- `expected_revision` and `expected_generation` fence mutations based on an earlier read.
- Non-idempotent creations take a key: `CreateItemRequest.request_id`, and `client_message_id` for messages, so retries never create or send twice.
- No 64-bit integers: counters, sizes and revisions are 32-bit, so JSON clients get plain numbers. Stream positions (the change feed, live content) are opaque cursor strings clients only send back.
- Long operations return a `Job`; their final state is read through domain services. `RestartAgent` and every lifecycle response can carry a job. Fast no-op or metadata-only operations may finish synchronously.
- `CreateItem` stays synchronous. With the default base, failed upstream synchronization falls back to the local integration branch and returns a warning. An explicit base does not synchronize.
- `override_capacity` on `SetItemStateRequest` and `StartOptions` bypasses deep-work capacity only for operator callers. CLI `--force` sets it for state changes and starts. Busy-agent force-stop remains a separate option.
- A failure after a durable step returns an error with a `PartialOutcome` detail.
- Times are absolute (`Timestamp`); clients parse human input such as "tomorrow".
- Files and stdin arrive as content; `checkout_path` only records where an attachment came from.
- A `FOLLOW_UP` sent while the agent works, or behind follow-ups already held, is held by the daemon (`internal/daemonapi/queued_messages.go`), not queued in the driver, where it could not be taken back. Held follow-ups are coordinator records listed in `Agent.queued`. When the agent settles, the oldest is delivered as an ordinary prompt under its sender's origin, with its own receipt; the next waits for the end of the turn it started. A stopped agent keeps them until it runs again; a closed item drops them. Delivery and `WithdrawMessage` hold the item lock, so a message is either withdrawn or handed to the agent, never both; a message the agent was handed has a receipt, and withdrawing it is refused. Held notices follow a delivered follow-up.
- The message of a start (`StartItem`, or `SendMessage` to a stopped agent) is held the same way before the start begins, and taken out once the agent has it. A start that fails, or a daemon that stops meanwhile, leaves it in `Agent.queued`; any later start delivers it, oldest first, and so does an agent that comes up late. A start without a prompt of its own adds no startup message while others wait. Cancelling the start's job takes the message back. A held message that fails five times on one runtime, or that the agent reports as not sent, waits for the next runtime; one whose delivery is uncertain is dropped, since sending it again could double it.
- An agent is a durable conversation that is running or not. How it runs is the daemon's business: clients see its state, mode, capabilities and a generation that changes on each start. `SendMessage` starts it when needed; `StartAgent`, `StopAgent` and `RestartAgent` are the explicit controls.
- An agent in TUI mode reports its `Terminal` (tmux socket, session, window, attached clients). Clients attach with tmux themselves; the daemon doesn't mediate attaching. TUI mode exists because native TUIs have interactions the API doesn't model (the agent's questions, permission prompts). The item's own tmux session with shell windows is a client feature, not core.

## Plumbing rules

Each plumbing call checks its preconditions atomically in the daemon, so a sequence of calls interrupted or interleaved with another client's never leaves an unsafe state. Clients composing plumbing pass fencing tokens and idempotency keys; the porcelain does the same internally, under the daemon's per-item lock.

Errors: `NOT_FOUND` (no such item, repository or profile), `INVALID_ARGUMENT` (malformed request), `FAILED_PRECONDITION` (the state does not allow it; nothing changed), `ABORTED` (a fencing token is stale; re-read and retry), `ALREADY_EXISTS` (a name or slug is taken), `PERMISSION_DENIED` (the caller's identity may not do it). A failure after a durable step carries a `PartialOutcome`.

### Item lifecycle

The states and what each requires of the item's resources:

| State | Checkout claim | Agent |
| --- | --- | --- |
| `BACKLOG` | none | not running |
| `ACTIVE` | optional (claimed by `EnsureWorkspace`) | optional |
| `CLOSED` | none | not running |

Transitions through `SetItemState`: backlog → active, active → backlog, active → closed (with a resolution), backlog → closed (with a resolution), closed → backlog. Closed → active goes through backlog. A transition whose target state's requirements are not met fails with `FAILED_PRECONDITION`, naming what is still held.

### Calls

| Call | Preconditions (else `FAILED_PRECONDITION`) | Token (else `ABORTED`) | Idempotent |
| --- | --- | --- | --- |
| `ItemService.CreateItem` | repository exists and is not archived; base resolves; agent profile exists | none | with `request_id` |
| `ItemService.UpdateItem` | none | `expected_revision` (optional) | yes: same values, same result |
| `ItemService.SetItemState` | target state's requirements above; closing requires a resolution | `expected_revision` (optional) | yes: already in the state succeeds without change |
| `ItemService.DeleteItem` | closed, no claim, agent not running; `confirm` | none | no: a second call finds nothing (`NOT_FOUND`) |
| `ItemService.MarkRead`, `DeferItem` | none | none | yes |
| `ItemService.AddBlocker` | item not closed; a blocking item exists and is not this one | none | no: each call adds a blocker |
| `ItemService.ClearBlocker` | none | none | yes: an absent blocker succeeds |
| `ItemService.AddNote`, `Attach` | item exists | none | no: each call adds a note |
| `WorkspaceService.EnsureWorkspace` | item active | none | yes: an existing claim is returned; a claim whose setup failed is set up again |
| `WorkspaceService.SetupWorkspace` | item active with a claim; agent not running | claim generation (implicit: results of a setup started for an older claim are discarded) | yes: a running setup is returned |
| `WorkspaceService.CommitWorkspace` | claim held; agent not running | none | yes: nothing to commit returns no commit |
| `WorkspaceService.ReleaseWorkspace` | agent not running; checkout clean after removing unchanged attached copies | none | yes: no claim succeeds |
| `WorkspaceService.SaveWorkspaceFile` | item active; claim held; checkout on the item's branch; file exists as UTF-8 text | claim ID and generation, SHA-256 of the content read | no: a retry with the same digest finds the saved content and fails with `ABORTED` |
| `AgentService.StartAgent` | item active with a claim whose setup succeeded (or was skipped); the profile's driver is configured | none | yes: running in the requested mode returns it; running in another mode restarts it when idle, else `FAILED_PRECONDITION` |
| `AgentService.StopAgent` | not busy, unless `force`; attached terminal clients need `confirm_attached_terminal` | none | yes: not running succeeds |
| `AgentService.RestartAgent` | running and idle | `expected_generation` (optional) | no: each call restarts |
| `AgentService.SendMessage` | item active with a claim; `PROMPT` needs an idle agent; `STEER` and `FOLLOW_UP` need a running, busy agent; the caller holds the control lease, or it is vacant and taken | `expected_generation` (optional) | with `client_message_id` |
| `AgentService.WithdrawMessage` | the message is one the daemon still holds (`Agent.queued`); `FAILED_PRECONDITION` once the agent took it, `NOT_FOUND` for an unknown ID; records `message.withdrawn` naming the actor | none (the item lock orders it with the delivery) | no: once withdrawn, `NOT_FOUND` |
| `AgentService.AbortTurn` | caller holds the control lease | none | yes: no turn running succeeds |
| `AgentService.UpdateAgentSettings` | values valid for the driver; changing a running agent needs the control lease | none | yes |
| `AgentService.SetAgentProfile` | the profile exists (`NOT_FOUND`); no agent runs for the item; once the item has a conversation, the profile uses its driver; settings as `UpdateAgentSettings`, and the driver validates the merged configuration (`INVALID_ARGUMENT`); records `agent.profile_changed` naming the actor | `expected_revision` (optional) | yes: the same profile and settings change nothing |
| `ControlService.AcquireControl` | taking from another holder needs `confirm` | `plan_token` required with `confirm`; stale or missing is `ABORTED` | yes: the caller\'s own lease is renewed |
| `ControlService.RenewControl`, `ReleaseControl` | the lease is the caller's | the lease ID | yes |
| `RepositoryService.IntegrateItem` | item's branch exists; no reconciliation pending; target branch exists | none | yes: an already-integrated branch succeeds without change |
| `RepositoryService.SyncRepository` | upstream configured; `RESET_TO_UPSTREAM` needs `confirm`; `CONTINUE` and `ABORT` need a pending reconciliation | none | yes for fast-forward |
| `RepositoryService` settings, setup, environment | values valid for the option schemas | `expected_revision` | yes |
| `RepositoryService.PutRepositoryFile`, `DeleteRepositoryFile` | path valid | none | yes |
| `AgentProfileService` changes | the default profile cannot be deleted | `expected_revision` | yes |

### Porcelain as plumbing

| Porcelain | Plumbing, in order |
| --- | --- |
| `StartItem` | `SetItemState(ACTIVE)`, `EnsureWorkspace` (unless `skip_setup`), `SendMessage` with the prompt or startup message (starting the agent), or `StartAgent` with `send_nothing` |
| `CreateAndStartItem` | `CreateItem`, then `StartItem` |
| `ShelveItem` | `StopAgent`, `ReleaseWorkspace`, `SetItemState(BACKLOG)` |
| `CloseItem` | `StopAgent` (with `force`), `CommitWorkspace` (with `commit_changes`), `ReleaseWorkspace`, `SetItemState(CLOSED)` |
| `ReopenItem` | `SetItemState(BACKLOG)`, then `StartItem` with `send_nothing` when `start` is set |

## Jobs, confirmation and reads

Job summaries are persisted in the daemon database before publication. A
disconnected client does not stop its job. Execution does not resume after
a daemon restart: every unfinished summary becomes `FAILED` with error
`interrupted by a daemon restart`. Its last recorded progress and partial
outcome remain available. Explicit cancellation
remains `CANCELLED`. History keeps the latest 500 finished summaries plus
all unfinished jobs. Evicted IDs return `NOT_FOUND`.

Every returned control plan carries an opaque `plan_token`. A confirmed
`AcquireControl` must echo the plan the caller saw. The daemon checks it
again at the controller-locked decision point and in queued acquisitions.
Changed ownership, runtime, interruption effects or relevant intent makes
it stale; `ABORTED` requires a new read and confirmation. Lease renewal
alone does not invalidate an unchanged plan. Tokens do not survive daemon
restart. The browser sends its displayed token rather than silently
fetching a different plan after confirmation.

List page tokens are offset-based and best-effort under concurrent changes.
Later pages may shift; there is no retained pagination snapshot.

`GetItemView` checks the item revision before and after assembling the
view. A changed revision causes a retry, then `ABORTED` if it stays
unstable. This is not an atomic snapshot of Git, processes, jobs or native
driver files. External observations can advance independently.

## Attention

The core holds the facts: each item's activity (requested, completed, read, unread, deferred), unread, blockers, observations, and `needs_attention`. It also holds ranking knobs that people or automation set: `priority`, `pinned`, `snoozed_until`. `ListItems` with `LIST_ORDER_ATTENTION` applies the daemon's built-in ranking and sets each item's `attention_group`. Any client can instead request another order and rank items itself from the same state, to suit its medium or the user. Customization works through state, never through code inside the daemon: automation such as auto-defer is a client that watches events and updates knobs.

## Plugins

Plugins run outside the daemon. The daemon keeps the registry and the options plugins declare.

- **Hooks** take part in core operations (checkout setup, agent environment). They are executables the daemon calls, through a declared contract.
- **Automation** (GitHub sync, auto-defer) is a client of this API: it watches events, calls the API, and keeps its own credentials. The daemon may supervise it, as scheduled jobs work today.
- **Commands** (`wi github`) run client-side. Subscription usage is a plugin both `wi usage` and the daemon run: the daemon checks every five minutes while its API is in use, serves the result through `SystemService.GetUsage`, and sets usage blockers from it.

## Web exposure

`wi web` serves the page and forwards its API calls, unchanged, to the daemon's socket with its own credential, under the tab's identity (`Wi-Client-Id`) and the user its proxy vouches for (`Wi-Client-Label`, believed only with that credential). The page uses the generated clients like any other client; `wi web` adds nothing to the API. It serves only what a browser needs at a URL: item attachments and checkout documents, so the browser can show or download them.

What `wi web`'s credential may call is a table in the daemon, `internal/daemonapi/exposure.go`, default deny: a test fails when a procedure is in neither list, so exposing a call to browsers is a reviewed line. Locally the browser is the operator and the allowed calls can already run code on the machine, so the table reduces surface and keeps secrets and irreversible operations out of a page bug's reach; with callers that are not the operator it becomes the authorization boundary.

| Service | The page may call | Refused, and why |
| --- | --- | --- |
| `ItemService` | `CreateItem`, `GetItem`, `ListItems`, `SearchItems`, `UpdateItem` (taking an item over), notes and attachments, blockers, `MarkRead` | `DeleteItem` (irreversible); `SetItemState`, `DeferItem`, `ResolveItem`, `ListItemEvents` (plumbing the page does not use) |
| `LifecycleService` | all: create and start, start, shelve, close, reopen | |
| `AgentService` | messages, `AbortTurn`, `AnswerQuestion`, history, live content, settings, `RestartAgent`, `SuggestTitle` | `StartAgent`, `StopAgent` (plumbing; the page uses the porcelain) |
| `ControlService` | all | |
| `ViewService`, `EventService` | all: `GetItemView`, `Watch`, `WatchChanges` | |
| `JobService` | all: `GetJob`, `ListJobs`, `WatchJob`, `CancelJob` | |
| `WorkspaceService` | files, documents, uncommitted changes, `CommitWorkspace` | `EnsureWorkspace`, `GetWorkspace`, `ReleaseWorkspace`, `SetupWorkspace` (plumbing) |
| `ReviewService` | everything the review panel does | `GetRevisionPatch` (unused) |
| `RepositoryService` | list, add, files, checkout setup, environment, `IntegrateItem` | `ReadRepositoryFile` (stored files can hold secrets); `ArchiveRepository`, `RestoreRepository` (irreversible for the page's purposes); renaming, upstream, sync and raw settings (operator commands) |
| `AgentProfileService`, `ScheduleService` | all | |
| `TokenUsageService` | `GetItemTokenUsage`, `QueryTokenUsage`, `ListModelPrices` | `RebuildTokenUsage` (operator command) |
| `SystemService` | `GetInfo`, `GetHealth`, `GetUsage` | `GetConfig` (configuration can hold secrets), `ListPlugins`, `RunDiagnostics`, `Shutdown` (operator's, from a terminal) |

The table in code is the reference; this summary groups it.

## CLI mapping

| CLI | API |
| --- | --- |
| `new`, `show`, `search`, `edit`, `events`, `state` | `ItemService` (`edit`'s editor stays client-side; `new` merges default labels from config and environment itself); `new --start` uses `LifecycleService.CreateAndStartItem`; `show` adds `WorkspaceService.GetWorkspace` for ahead/behind |
| `note(s)`, `attach`, `attachment(s)` | `ItemService` notes and attachments |
| `workspace status\|ensure\|setup\|release` | `WorkspaceService` |
| `agent runtime`, `agent status`, `agent settings`, `agent control`, `agent monitor` | `AgentService` (`runtime ensure\|stop` become `StartAgent`, `StopAgent`) |
| `agent profile` | `AgentProfileService` |
| `list`, `attention queue\|activity\|defer` | `ItemService.ListItems`, the item's attention activity, `DeferItem` |
| `terminal status\|ensure\|enter\|close` | `AgentService.GetAgent` reports the TUI agent's terminal and `StartAgent` starts one; attaching runs client-side with tmux. The item's shell session is a client feature |
| `switch`, `next`, `pick` | Client-side selection over `ListItems`, then attaching |
| `start`, `resume`, `shelve`, `close`, `reopen` | `LifecycleService`, `AgentService.StartAgent` |
| `merge` | `RepositoryService.IntegrateItem` |
| `wait`, `blocker`, `delete` | `ItemService` |
| `repo ...` | `RepositoryService` |
| `info`, `version`, `daemon status\|doctor`, `shutdown`, `config` | `SystemService` |
| `usage item\|stats\|prices\|rebuild` | `TokenUsageService` |
| `daemon start\|stop`, plugin commands, `usage [show]` | Client-side: service control, and plugin commands that may call the API |

## Monitoring and future work

`wi agent monitor` follows live content. The separate normalized event-monitor
mode and its selection options are removed; live content and the change feed
cover monitoring. No `WatchAgentEvents` RPC is planned by this revision.

What an item's agent may call is decided in `internal/daemonapi/access.go`:
calls on an item need a level on it (view, message, control, integrate,
manage), which the agent has on its own item and its delegations and
otherwise from access entries (`ItemService.ListAccess`, `GrantAccess`,
`RevokeAccess`); some calls are a person's only; the rest are open to every
item. A test requires every procedure to be classified. Lists and search show
an agent only the items it may view. Refusals carry an `AccessDenied`
detail.

A gated terminal relay, structured native-agent questions/permissions and
a separately versioned executable-hook protocol also remain future work.
Event payloads and effective configuration retain their existing JSON
string fields. Jobs report progress and outcome; domain getters provide
final results.
