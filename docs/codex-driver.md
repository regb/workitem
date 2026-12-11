# The Codex driver: design notes and verification

The user-facing description is in the site's *Agents and conversations*
page (`docs/src/content/docs/concepts/agents.md`, section Codex). This note
records what the driver (`internal/agentdriver/codex`) relies on in Codex,
and how it was checked, for whoever moves the tested version.

## Tested versions

`minVersion` and `testedVersion` in `internal/agentdriver/codex/appserver.go`:
0.177.0 is the oldest Codex the driver starts, 0.177.1 the one it was
tested with; a newer one starts with a warning in the runtime's log. The
slot image (`scripts/slot-image/Containerfile`, `CODEX_VERSION`) installs
the tested version. `testdata/rollout-0.177.1.jsonl` is a real rollout of
that version, scrubbed, that history and observation tests replay.

To move the version: run the live checks below with the new one, update
the rollout fixture from a real run, then the constants and the image.

## What the driver relies on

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
  changed: runtimes and the person's own Codex coordinate their refreshes.
- Every socket the app server listens on lives in `/tmp/codex-daemon-UID`
  (codex-rs/uds/src/daemon_directory.rs), whatever `TMPDIR` or
  `CODEX_HOME` say, behind a link at the requested path. A process sandbox
  denies it, so TUI mode is unavailable there.
- Codex reads the system trust store through the platform; a seatbelt
  sandbox hides it. With `SSL_CERT_FILE` set, Codex uses that bundle.

## Live checks done for 0.177.1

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
