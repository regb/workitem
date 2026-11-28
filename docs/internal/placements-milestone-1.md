# Host slots, milestone 1

`internal/app/core/workspace/slot.go` defines `Slot`, `Slots`, and the host implementation. A slot provides checkout identity, file access, status, commit, and process execution. `Slots.Slot(ctx, m model.Manifest)` takes the claim from the already-resolved manifest and refuses an absent claim. Acquisition and reads do not scan manifests or re-resolve the item. `Save`, `CommitAll`, and `Exec` re-resolve only `m.ID` and reject a changed claim ID or generation before acting.

File helpers retain their existing safety and content-fencing rules. Search ranking moved from `daemonapi` to `workspacefiles`, so both checkout and commit searches still use the same ranking. No `os.Root` migration is included.

`Exec` retains the run-command exit-status and process-group cancellation behavior. Its request also supports relative working directories, streams, and an optional terminal size. Terminal execution uses a PTY with merged output on stdout. Its stdin-copy goroutine can outlive the command when stdin stays open and blocks in Read; milestone 2 must handle that lifetime.

## Routed callers

- `app/workspace_files.go`: list, read, document read, save, and search.
- `app/workspace_commit.go`: branch/status inspection and commit. Attached-copy removal remains in the application composition.
- `app/run_command.go`: execution. Environment preparation remains unchanged.
- `App.WorkspaceStatus`: claimed-checkout status.
- `daemonapi/workspaces.go`: search now calls the application rather than using a claim path directly. Existing status, commit, and command handlers reach the slot through their application methods.

The API and CLI contracts are unchanged. Setup, materialization, release, reviews, integration, observation, and agent/terminal startup have not been migrated.

## Remaining path exceptions

`internal/app/slot_boundary_test.go` loads production packages with type information and checks the selected field's identity. It catches pointer, alias, and promoted selections, not just expressions spelled `Claim.Path`. It rejects new files and stale exception entries. Test fixtures are not loaded.

The remaining 20 production files are:

```
internal/app/adapter/tmux/terminal/service.go
internal/app/agent_conversation.go
internal/app/agent_environment.go
internal/app/agent_project_trust.go
internal/app/agent_runtime.go
internal/app/attached_copies.go
internal/app/core/primaryagent/conversation.go
internal/app/core/primaryagent/execution_path.go
internal/app/core/primaryagent/observation.go
internal/app/integration_merge.go
internal/app/repository_files.go
internal/app/review.go
internal/app/review_records.go
internal/app/usecase_shelve_archive.go
internal/app/workspace_setup.go
internal/coordinator/external_observer.go
internal/coordinator/notes.go
internal/daemonapi/server.go
internal/model/manifest.go
internal/store/store.go
```

## Differences from the design's main snapshot

- `App.WorkspaceStatus` currently has no ahead/behind fields. `GetWorkspace` still obtains those through `ShowWorkItem`, as before. This milestone preserves that split.
- Slot acquisition takes the caller's resolved manifest rather than the claim-only signature in the original design. Every routed caller already has that manifest, so file views no longer scan all items. Mutations retain per-item claim fencing.
- This checkout has no `scripts/build-web`, `web/`, or `internal/web/`. The specified web test command cannot run here. The similarly named `docs/` npm project is the documentation site, not the work-item web client.

## Checks

The host-slot tests cover every operation, absent claims, acquisition from stale resolved manifests, stale/replaced/released claim fencing, process-group cancellation, and PTY execution. A new API test exercises all routed handlers against one host checkout. Existing API and CLI end-to-end tests remain unchanged.

Passed `go test ./...`, an uncached `go test ./cmd/wi -run '^TestCLIAPIEndToEnd$' -count=1`, and `go test -race ./internal/app/core/workspace -run TestHostSlot -count=1`. `scripts/install-local` built only the item-local executable, which was smoke-tested with isolated HOME and XDG roots. The web test command failed because its script is absent, as noted above.

Repeated suite runs also encountered two timing failures: `TestReviewsNotifyTheAgent/busy` timed out starting an agent, and `TestSystemSchedulesStartItemsLikeTheDashboard` timed out waiting for history. The schedule test passed in isolation, and subsequent full-suite runs passed. Those tests were not changed.
