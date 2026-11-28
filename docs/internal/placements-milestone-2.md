# Host slots, milestone 2

This migration keeps local worktree mode and the public API unchanged. It does not add placement profiles, enclosed slots, clone transfer, or store-only integration. The work is split into checkout/observation and agent/terminal commits.

## Checkout and preparation

`core/workspace/host_pool.go` owns local worktree allocation, branch preparation, reuse, and release checks. Workspace policy still publishes claims and retains successful durable steps when a later operation fails. Host availability and checkout status live in the host implementation.

Setup commands run through `Slot.Exec`. The bundled files hook calls the slot's repository-file adapter, preserving copy records, tracked-file shadowing, skip settings, and cleanup of unedited copies. Hooks still receive their host path for existing trusted plugin behavior. The setup claim marker is read and written by the host slot. `.envrc` remains a host preparation plugin concern.

Attachment-copy detection and removal use the slot, retaining the existing regular-file, size, and digest checks. Removals, setup marker writes, repository-file copies, and other mutations check claim identity and generation.

Review capture validates and snapshots the host checkout through the slot. Snapshot and review-path data live in `app/contract`; workspace core does not import the Git adapter. Working-tree reviews read through the slot, while retained review snapshots are still read from the owned store.

Merge source-side branch checks, status, commit, cleanliness, ignored paths, and rebase use the slot. Store-side ref publication and review evidence retain their existing order and partial outcomes. Local merging still rebases the worktree when needed; store-only integration belongs to clone mode, not this migration.

`Export` and `Import` check the captured claim fence but transfer nothing in worktree mode. Review capture exports before taking its snapshot. Merge exports committed source work and imports after advancing the continuation branch. Release exports before clearing the claim.

## Observation and rendering

The coordinator defines the small read-only `ObservationSlot` interface. Daemon API composition supplies workspace slots; the coordinator imports no workspace core package. Worktree observations still use one atomic Git snapshot of HEAD, branch, and porcelain status, with the existing checkout-key fence and setup-failure handling. Notes obtain their checkout HEAD through the same injected reader.

Primary-agent observation receives slot identity and snapshots through callbacks using `app/contract` data. It has no dependency on workspace core or tmux composition. API rendering reads slot identity without touching checkout files, so a missing host directory still renders its recorded path.

## Agents and terminals

Agent environment, conversation placement, project-trust validation, launch working directory, and pane-path checks obtain their checkout identity from the slot. The runtime host retains the runtime record, credential, bootstrap/event/control sockets, and canonical conversation ownership.

The actual driver process runs through `Slot.Exec`, injected into `agentdriver.Run` without making the driver host depend on workspace core. TUI drivers inherit their existing tty and runtime process group rather than getting a second PTY. Bootstrap cancellation now interrupts both accept and read; an execution failure before bootstrap retains its original error.

Host terminal sessions obtain their working directory from `Slot.Path()` and otherwise let tmux launch shells directly. Their default-command and default-shell are neither queried nor changed. Opening a window or split therefore needs no daemon connection, application construction, or session-pinned claim generation.

The daemon-owned `internal-slot-shell` helper and `configureSlotShell` remain available for future enclosed kinds, but host composition does not wire them in. Tests cover both new and existing host sessions and reject any helper command or shell-setting access. The unused helper retains its own claim fencing and shell behavior tests for later enclosed-slot work.

`ExecRequest` and terminal dimensions now live in `app/contract`, with workspace aliases. Optional argv0 and process-group inheritance preserve shell and agent launch semantics. For allocated PTYs, stdin must be an `io.ReadCloser` whose Close unblocks Read. Exec closes and joins its input copy when the process ends, fixing the milestone-1 goroutine lifetime limitation. Production driver launches inherit their tty and do not use this allocated-PTY path. Host shells are launched directly by tmux.

## Claim-path exceptions

The operational exception list is empty. `internal/app/slot_boundary_test.go` retains only:

- `internal/model/manifest.go`: the record's field, presence calculation, and record representation.
- `internal/store/store.go`: persistence validation, serialization-related normalization, and lookup of records by their stored checkout path.

These are storage operations, not checkout execution or file adapters. The type-aware boundary test continues to reject new operational claim-path readers and stale exception entries.

## Fit with the design

- Host pooling remains in-process in workspace core, separated into host implementation files. No external slot-driver protocol or placement records are introduced early.
- Setup's existing plugin contract remains host-compatible. Two optional callbacks route bundled setup commands and repository-file copying through the slot now. Teaching every trusted plugin about non-host execution and upload remains milestone 3.
- Host review snapshot creation remains a distinct slot operation after no-op export. Clone exports, quarantine refs, and transfer results remain later work.
- Worktree integration retains its existing rebase and target-worktree synchronization behavior. This milestone does not implement the later store-only integration design.
- As recorded for milestone 1, this checkout has no work-item web client or web-test script.

## Checks

Both commits passed `go test ./...`, including the unchanged `cmd/wi/e2e_test.go`. Neither that file nor protected documentation/instruction files changed.

For the first commit, both timing-sensitive packages were run with `-count=2`. `cmd/wi` passed. Whole-package daemon API repeats encountered schedule/history, notice-delivery, and agent-start readiness timeouts; the affected tests passed together with `-count=2` in a focused retry. Earlier milestone notes already record the review-start and schedule-history flakes. Follow-up item `01M8J25BFKCZ1A9T2R3G3H5G29` tracks these failures and revision-conflict diagnostics; this migration does not change their tests or timeouts.

For the second commit, standalone `go test ./internal/daemonapi -count=2` and `go test ./cmd/wi -count=2` both passed. An additional whole-package repeat hit failed-start/resume readiness timeouts in daemon API tests; those tests passed with `-count=2` on focused retry. An unmodified archive of baseline `6b91b7a` also failed a repeated daemon API run on the same 10-second readiness timeout class, with an empty runtime log and revision-conflict diagnostics. That evidence is in the follow-up item. Focused workspace, primary-agent, application, tmux, driver-host, protocol, and plugin tests passed. Race checks cover host slot execution, claim fences, observer injection, and driver bootstrap/executor ownership. Bootstrap tests also cancel blocked accept and partial-hello reads. Shell tests check claim fencing, checkout cwd, and nonzero exit status.

`scripts/install-local` built only the item-private executable. A fake-driver smoke test ran with empty HOME and XDG roots, its own daemon and tmux socket. Both headless and TUI agents accepted prompts and follow-up, merged work, and shelved cleanly. The initial, pre-review TUI checks included new-window/split helpers in a checkout subdirectory and custom shell settings. Review removed helper wiring from host sessions; the host regression test now verifies that tmux shell settings stay untouched. No credentials or login state were copied, and the shared executable and live daemon were not changed.

### Review correction and rebase

The two commits were rebased onto `de3fcc0`. `git range-diff` confirms that the approved first patch is unchanged. Host shell-helper wiring was removed from the second patch; the helper remains dormant for future enclosed kinds. `TestHostSlotSessionKeepsTmuxShellSettings` checks slot cwd and rejects helper use or default-command/default-shell access for both new and existing sessions.

After rebasing, `go test ./...` and `go test ./cmd/wi -count=2` passed. The first `go test ./internal/daemonapi -count=2` encountered the known reopen/readiness timeout; the affected lifecycle test passed twice in isolation, and a second whole-package `-count=2` run passed. No test timeouts were changed.

A clean private build passed isolated fake-driver headless and TUI startup, prompts/follow-up, merge, and shelve. The host session retained its empty tmux default-command, and a new window and split opened in a checkout subdirectory with the private daemon stopped. No shared executable or live daemon was changed.

## Real-agent checks left after review

Run these on the reviewed live install, using its normal credentials rather than copying them into an isolated HOME:

- Pi, headless and TUI: start and resume an existing conversation in the claimed checkout; verify project trust, skills, environment, canonical conversation writes, and live content.
- Pi, headless and TUI: prompt, follow-up, steering, abort, settings, and a pending question/answer; stop and restart the runtime, checking tty input and descendant cleanup.
- Claude, headless and TUI: start and resume with its normal login/Keychain and project trust state; verify cwd, native transcript writes, event/control sockets, and TUI pane ownership.
- Claude, headless and TUI: prompt, follow-up, abort, settings, pending questions/answers, and runtime stop/restart, including native TUI keystroke control and descendant cleanup.
- With each real driver idle, merge and shelve; reopen/resume the retained conversation. Check ordinary login shells and new windows/splits still honor the operator's tmux shell/default-command configuration.

Enclosed-agent, remote-transport, and sandbox policy checks belong to their later milestones.
