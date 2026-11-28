# Host slots, milestone 2

This migration keeps the local worktree mode and public API unchanged. It does not add placement profiles, enclosed slots, clone transfer, or store-only integration.

## Checkout and preparation

`core/workspace/host_pool.go` owns local worktree allocation, branch preparation, reuse, and release checks. Workspace policy still publishes claims and retains successful durable steps when a later operation fails. Host availability and checkout status live in the host implementation.

Setup commands run through `Slot.Exec`. The bundled files hook calls the slot's repository-file adapter, preserving copy records, tracked-file shadowing, skip settings, and cleanup of unedited copies. Hooks still receive their host path for existing trusted plugin behavior. The setup claim marker is read and written by the host slot. `.envrc` remains a host preparation plugin concern.

Attachment-copy detection and removal use the slot, retaining the existing regular-file, size, and digest checks. Removals, setup marker writes, repository-file copies, and other mutations check claim identity and generation.

Review capture validates and snapshots the host checkout through the slot. Snapshot and review-path data live in `app/contract`; core workspace policy does not import the Git adapter. Working-tree reviews read through the slot, while retained review snapshots are still read from the owned store.

Merge source-side branch checks, status, commit, cleanliness, ignored paths, and rebase use the slot. Store-side ref publication and review evidence retain their existing order and partial outcomes. Local merging still rebases the worktree when needed; store-only integration belongs to clone mode, not this migration.

`Export` and `Import` check the captured claim fence but transfer nothing in worktree mode. Review capture exports before taking its snapshot. Merge exports committed source work and imports after advancing the continuation branch. Release exports before clearing the claim.

## Checks

The first commit passed the full Go suite, including the unchanged CLI end-to-end test, focused workspace/application/plugin tests, and a private-build smoke test with the fake driver in both headless and TUI mode. The smoke used empty HOME and XDG roots, a private daemon and tmux socket, and exercised prompts, follow-up, shell working directory, merge, and shelve. No credentials or login state were copied.

Both timing-sensitive packages were run with `-count=2`. `cmd/wi` passed. Whole-package daemon API repeats encountered schedule/history, notice-delivery, and agent-start readiness timeouts; the affected tests passed together with `-count=2` in a focused retry. Earlier milestone notes already record the review-start and schedule-history flakes. Follow-up item `01M8J25BFKCZ1A9T2R3G3H5G29` tracks the timing failures and revision-conflict diagnostics; this migration does not change their tests or timeouts.

## Observation

The coordinator defines the small read-only `ObservationSlot` interface. Daemon API composition supplies workspace slots; the coordinator imports no workspace core package. Worktree observations still use one atomic Git snapshot of HEAD, branch, and porcelain status, with the existing checkout-key fence and setup-failure handling. Notes obtain their checkout HEAD through the same injected reader.

API rendering reads slot identity without touching checkout files. A missing host directory therefore still renders its recorded path.

Agent launch and terminal routing follow in the second commit.
