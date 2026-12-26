---
title: Data and diagnostics
description: Locate wi data, inspect the daemon, and understand what to back up.
---

Use `wi info` instead of guessing paths:

```bash
wi info
wi info --json
wi info data-root
wi info socket
```

`wi info` asks the daemon (`SystemService.GetInfo`) for its version, API version, data root and default agent profile; `socket` is the socket the command reached it on, `operator-credential` the file holding your credential, and `caller` who the daemon took the command to be. Path resolution follows the XDG base directory specification; see [Endpoint and credentials](../api/#endpoint-and-credentials).

## What to back up

Back up the data root reported by `wi info data-root`. It contains:

- `wi.db`, which stores the repository registry, work-item metadata, lifecycle, labels, event history, workspace and agent records, [token usage](../../concepts/token-usage/) totals, and the summaries of recent [jobs](../api/#conventions)
- `repositories/<id>.git`, the independent Git stores containing native remote/branch-tracking config, integration and task branches, and pinned created-from commits
- managed worktrees, including any uncommitted state
- each item's `DESCRIPTION.md`
- driver-owned native conversations, including Pi JSONL files

Git owns repository objects, refs, remote URLs, and branch tracking. Their current values are read from Git; timestamped observations and historical operation snapshots in `wi.db` are not substitute authority. Descriptions and native conversations are also not duplicated in the database. Back up the complete data root rather than selecting individual files.

Logs, control sockets, cached helper files, and terminal process records live under the XDG state, runtime, or cache directories. They are operational files, not work-item history.

Do not edit `wi.db` or native conversation files manually. For a consistent backup, stop writers and keep the executable matching the database checkpoint. Moving a data root also requires repairing concrete Git worktree paths; copying `wi.db` alone is insufficient.

The current database uses schema 8. The daemon upgrades schema 5, 6, or 7 on startup after publishing a complete, private, synced snapshot at `wi.db.schema-N.bak`. A backup left by an earlier attempt must match the current pre-upgrade database; incomplete, stale, symlinked, or non-private backups block the upgrade and remain untouched. Preserve such a file elsewhere before retrying. The schema 5 upgrade turns `working` into `active`, `archived` into `closed`, and each `waiting` item into an `active` one with an external blocker. Other older schemas still require an explicit offline migration.

Keep the old executable until the transition is complete. Stop the old daemon with its matching build before starting the new one. Clients check the daemon's API version with `SystemService.GetInfo` and refuse a different major version; builds from before the API cannot talk to an API daemon, and an API client cannot talk to an older daemon, so stop an older daemon with its own build.

## Database size

`wi daemon status` shows the size of `wi.db`, how much of the file is free, and what fills the rest (`GetHealthResponse.database`). The daemon measures the contents shortly after it starts and then hourly.

The history of what was done to items (created, edited, started, merged, closed) and its event IDs are kept forever: an ID is what refuses a command that already ran. Two things are pruned once older than the [receipt retention](../configuration/#receipt-retention), 7 days by default: command receipts, the stored results of commands, and the events agents report as they work (turns, tools, messages), which are most of the history. So `wi events` shows an agent's activity for that long only; its conversation keeps all of it. The daemon prunes in small batches in the background, when it starts and hourly; a first run over many old receipts takes minutes, and a restart meanwhile is harmless.

A command retried after its receipt was pruned does not run again: it fails with `FAILED_PRECONDITION`, saying that its ID was already used and its receipt has expired. A command that had changed nothing left no trace, so its retry is judged like a new command, against the revision it expects. The `request_id` of an item creation has no such limit: it names the item it created for as long as history does.

Pruning leaves free space inside the file, which later writes reuse. To give it back to the disk, the daemon compacts a database of at least 64 MB when it starts and finds half of the file free. It writes the copy to `wi.db.compact`, compares it with the original, and only then puts it in place, so an interruption at any point leaves a complete database. The commands waiting for the daemon say that it is compacting, and wait for as long as it does; a few gigabytes take under a minute. Without enough free disk space for the copy, the daemon logs it and starts with the database as it is.

## Observation freshness

The daemon checks active worktrees when it starts and every 10 seconds in the background. Processes refresh every 2 seconds and conversations every 500 ms. `wi list` ranks the latest projections without waiting for those refreshes. Use `wi list --inspect` to re-observe agents, worktrees and conversations before listing. The API does the same when `ListItems.inspect` is true. `wi workspace status` reads the selected checkout's state from the daemon.

The daemon does not watch every filesystem change. A cached observation can therefore remain stale until the next reconciliation. Clients learn about changes the daemon does see from its change feed (`EventService.WatchChanges`) instead of polling. An open picker is also a frozen snapshot; close and reopen it to refresh.

## Diagnose the local daemon

Ordinary commands start the daemon when needed, unless a service manager owns
it (see [Managed daemon](../configuration/#managed-daemon)):

```bash
wi daemon status
wi daemon doctor
```

`status` reports the daemon's health and its [database's size](#database-size) (`SystemService.GetHealth`); `doctor` runs its diagnostics (`RunDiagnostics`): the database's schema and event sequence, and the observation projection's warnings. Run the daemon in the foreground when startup itself is failing:

```bash
wi daemon serve
```

If the daemon is unavailable, commands fail without changing the item: no command falls back to doing the work itself. The daemon writes its log to `daemon.log` under its XDG state directory. When a write waits or runs for more than a second, the log gets a line starting `wi: slow writes at`, at most one every ten seconds. It names the operations and says how long each waited and ran. See [Troubleshooting](../troubleshooting/) for common recovery steps.

## Shut everything down

```bash
wi shutdown
```

Shutdown asks the daemon (`SystemService.Shutdown`) to stop tracked agents, close wi-owned tmux sessions, and stop itself last; the command follows its job until the daemon goes away. It does not stop the tmux server or search for processes by name. A service-managed daemon stops its agents and terminals and keeps running.

Busy or uncontrollable agents remain running unless you request verified force cleanup:

```bash
wi shutdown --force
```

Force cleanup stops a process only after the daemon verifies that it still belongs to the recorded agent.

## Privacy and access

Data directories and daemon endpoints are restricted to the current user.

The daemon's socket accepts only the current user, and every call presents a credential: yours, `wi web`'s, or an agent's, which identifies its item. The credentials live in the data root and agents' state directories, readable by you only. See [Endpoint and credentials](../api/#endpoint-and-credentials).

The database stores compact agent events, not complete prompts, responses, text deltas, tool arguments, paths, or error text. Full conversation content remains in driver-owned native files.
