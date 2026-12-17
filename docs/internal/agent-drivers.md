# Agent driver notes

What the bundled drivers rely on in the agents they run, and the limits that follow. The user-facing description is the site's *Agents and conversations* page; the protocol is in the *Agent driver protocol* reference.

## Claude

### Output

- **Headless** runs one persistent `claude --print --output-format stream-json --include-partial-messages` process, which gives API text deltas (chunks, not one token per frame). It requires Claude Code 2.1.299 or later and checks `msg_lifecycle_v1`, `request_marker_lists_v1`, `interrupt_receipt_v1` and `interrupt_cancel_queued_v1` on each native `system.init`; a missing capability fails the runtime before model output is accepted. A newer version number alone does not establish compatibility.
- **TUI** gets whole-line batches from `MessageDisplay`. The CLI refuses `--include-partial-messages` without `--print`, so the native TUI has no deltas. Do not proxy authenticated model requests, patch the Claude executable, or run a second writer against the native conversation to obtain them.
- The driver invokes the installed CLI with its existing authentication. It implements no subscription OAuth and copies no credentials.
- Native frames and transcripts are private: none goes into retained events, and tests use the synthetic fixture in `internal/agentdriver/claude/testdata/`.
- An interrupt response must carry `still_queued` and, when queued cancellation was asked, `cancelled` arrays. Without them the interruption stays uncertain rather than confirmed. A native aborted terminal reason is a failed turn even when the result subtype says `success`.

### No atomic idle guard

An atomic idle guard checks native turn state and applies or rejects a command in the same native operation, covering manual input, queued messages, tool continuations, background completions and cross-session messages. Claude offers none: the SDK's message priorities (`next`, `later`, `now`) deliver, defer or interrupt, and never reject when busy; its query methods interrupt or close unconditionally; an idle notification is an observation, not a reservation.

So `idle_guard` stays false in both modes, and idle-only prompts are checked against observed status. Driver locks, hook timestamps, editor readback or longer grace periods cannot close the race, since native work can start between inspection and action. Change this only for a documented native compare-and-submit operation that passes race tests.

### Delivery to a TUI

Tmux silently discards `paste-buffer` and `send-keys` while pane input is disabled, as it is while a browser controls the agent. For an input-off pane the driver writes a private mode-0600 input file and uses `pipe-pane -I`: bracketed-paste bytes, a check of the resulting editor text, then the submission shortcut through a second pipe. Keyboard input stays disabled, existing pipes are not replaced, and the pipe guard rechecks the pane PID, dead state, copy mode and absence of a pipe.

Queue acceptance is not native confirmation. Runtime events keep `queued`, `submitted`, `confirmed`, `not_sent` and `uncertain` delivery facts, and a runtime-and-command-fenced projection keeps the latest across daemon restarts; a confirmation never regresses to a later timeout.

- Startup prompts and steering wait up to 30 seconds for native confirmation. A timeout means accepted but unconfirmed; nothing is cancelled or resent.
- Follow-ups acknowledge queue acceptance at once (`accepted`, not `delivered`).
- A retry with the same `client_message_id` on the same runtime deduplicates instead of typing again. Reservations do not move to a replacement runtime.
- After `not_sent`, fix the cause and submit the original task under a new `client_message_id`. After `uncertain` or a timeout, read native history and delivery events first; never resend automatically.
- No task text or image bytes go into compact events or the delivery projection.

`TMPDIR=/tmp go test ./cmd/wi -run '^TestClaudeStartupDelivery$' -count=1 -v` reproduces the input-off case with a fake Claude process.

## Codex

### Tested versions

`minVersion` and `testedVersion` in `internal/agentdriver/codex/appserver.go`:
0.177.0 is the oldest Codex the driver starts, 0.177.1 the one it was
tested with; a newer one starts with a warning in the runtime's log. The
slot image (`scripts/slot-image/Containerfile`, `CODEX_VERSION`) installs
the tested version. `testdata/rollout-0.177.1.jsonl` is a real rollout of
that version, scrubbed, that history and observation tests replay.

To move the version: run the live checks below with the new one, update
the rollout fixture from a real run, then the constants and the image.

### What the driver relies on

- `codex app-server` speaks newline-delimited JSON-RPC on standard input
  and output (`acp.Conn`), or WebSocket text frames on a unix socket with
  `--listen unix://PATH` (`internal/agentdriver/codex/websocket`).
  Unknown notifications, server requests and error codes are tolerated:
  notifications are ignored, unknown requests answered with -32601.
- Codex refuses a rollout whose canonical path is not its canonical name
  under `CODEX_HOME/sessions`, so a symlinked or hard-linked rollout cannot
  be the conversation wi keeps (`nofollow` also refuses links). Each
  runtime copies the rollout into its overlay home and mirrors appended
  lines back to the locator (`mirror.go`); `thread/resume` finds it there.
- A thread's rollout exists only after something is recorded in it: the
  driver injects a developer note (`thread/inject_items`) at creation.
- `account/login/start {type: apiKey}` logs in with an API key; the app
  server ignores `CODEX_API_KEY` and `OPENAI_API_KEY` in its environment.
- Writing `auth.json` (codex-rs/login/src/auth/storage.rs and
  storage_file.rs at rust-v0.177.1): `save` resolves `auth.json` symlinks
  to their target, writes a temporary file in the target's directory and
  renames it onto the target, so an overlay's link to the account's
  `auth.json` survives a refresh and the account's file is replaced
  atomically; a hard-linked file is refused. Writers lock
  `CODEX_HOME/auth.lock`, which the overlay links to the account's, and
  `compare_and_save` refuses to commit over credentials another process
  changed: runtimes and the person's own Codex coordinate the write of a
  refresh, not the refresh itself. Codex's refresh lock is within one
  process and network requests never hold `auth.lock`, so two runtimes
  can send the same refresh token at once; Codex reloads the file before
  refreshing, which keeps that window small.
- Every socket the app server listens on lives in `/tmp/codex-daemon-UID`
  (codex-rs/uds/src/daemon_directory.rs), whatever `TMPDIR` or
  `CODEX_HOME` say, behind a link at the requested path. A process sandbox
  denies it, so TUI mode is unavailable there.
- Codex reads the system trust store through the platform; a seatbelt
  sandbox hides it. With `SSL_CERT_FILE` set, Codex uses that bundle.

### Live checks done for 0.177.1

On macOS (arm64), with wi's development build in isolated roots
(`wi-smoke`):

- Host, headless, the person's ChatGPT login through a `config_dir`
  account: a turn, a tool call, a steer recorded mid-turn, a live reasoning
  change (low to medium, seen in the rollout's `turn_context`), rate-limit
  snapshots, and a new runtime resuming the thread. The account's
  `auth.json` and `config.toml` were unchanged afterwards (no refresh was
  due), and the overlay held links, not copies.
- Host, TUI: wi's prompt shown in Codex's TUI, a prompt typed in the pane
  recorded in the conversation, `/quit` stopping the runtime.
- docker (colima) and apple slots, headless and TUI, image
  `scripts/slot-image` with Codex 0.177.1: an API-key account's key reached
  OpenAI (a dummy key, refused with 401 and reported as an authentication
  failure), the rollout and the thread binding mirrored back to the host,
  and a new runtime resuming the thread.
- seatbelt: headless reaches OpenAI with the certificate bundle the driver
  supplies; TUI fails with a message naming why.

Not checked live: a real turn in a container or VM (no API key was
available), a forced token refresh, and settings chosen in the real TUI's
`/model` picker (the fake TUI covers the protocol path).
