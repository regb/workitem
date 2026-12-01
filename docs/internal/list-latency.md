# Attention list latency

Measured on macOS arm64 using baseline `35999954ac6f` and this change. Baseline sources came from `git archive`, not another worktree. All builds, daemons, credentials, HOME and XDG roots were private. No shared install or operator daemon was used.

## Changes

- Ordinary attention-ranked `ListItems` uses the existing actionability projection. It does not import conversations, reconcile observations, acquire the domain mutex or start a write transaction. The picker's existing freshness barrier remains unchanged.
- `wi list` no longer requests synchronous inspection by default. `--inspect` requests it explicitly; `--no-agent` still omits agent display and prevents inspection.
- Manifest enumeration loads the repository registry once, rather than once per manifest. Single-manifest repository resolution reads only the named registry entry.
- Visibility checks use the request's manifest snapshot for caller and owner-chain lookups. Previously an item caller caused repeated canonical-manifest loads, JSON round trips and repository resolution for every potential row.
- Delegated rows omitted by the request are discarded before observation assembly.
- Job lists read immutable, atomically published membership and job values. They neither acquire the registry/persistence mutexes nor clone unrelated jobs. Retention pruning remains on registry writes and completion.
- Additive API fields supply `ItemSummary.repository_name` and `ListItemsResponse.deep_work_active`. Capacity counts visible, non-delegated active deep items before filters and pagination. Text rendering needs neither a second list nor live repository views. Plain `wi list` goes from five serial RPCs to three: GetInfo, ListItems, ResolveItem. JSON still uses GetInfo and ListItems and prints the API response.

## Results

Times below are milliseconds, nearest-rank percentiles. The handler and coordinator runs each collect 300 samples per operation. The socket/CLI run collects 100 each.

| Operation | Before p50 / p95 / p99 / max | After p50 / p95 / p99 / max |
| --- | --- | --- |
| Unranked handler, one visible row | 57.43 / 62.79 / 86.07 / 93.11 | 16.19 / 23.36 / 26.65 / 30.84 |
| Attention handler, one visible row | 82.45 / 93.17 / 115.23 / 122.32 | 19.12 / 26.00 / 35.35 / 55.92 |
| Socket attention API, CPU pressure | 236.89 / 312.29 / 356.64 / 368.23 | 71.49 / 137.36 / 301.64 / 457.27 |
| Plain text CLI, CPU pressure | 1119.23 / 1344.26 / 1404.14 / 1408.66 | 146.09 / 272.98 / 413.05 / 776.38 |
| Coordinator ranking | 38.50 / 49.11 / 63.03 / 69.02 | 10.72 / 17.91 / 20.20 / 23.15 |
| Coordinator manifest enumeration | 10.81 / 16.49 / 20.92 / 31.99 | 11.69 / 21.20 / 22.40 / 24.02 |

The opt-in socket/CLI test enforces a one-second sample budget. Both pass after the change; the baseline CLI fails it. This is an empirical regression threshold, not a hard real-time guarantee under arbitrary scheduler or filesystem stalls. Explicit inspection is outside that budget.

The manifest-only wall-time result is noisy and does not show a median improvement under these writes. The whole unranked baseline does improve. CPU profiles account for 8.65 CPU seconds in the baseline handler versus 2.80 after, across the same 600 calls. Visibility alone consumed 4.97 CPU seconds before, almost all in repeated canonical-manifest loads. Manifest enumeration consumed 1.57 CPU seconds before and 1.07 after. Remaining CPU work includes manifest JSON encoding/decoding and projected ranking.

## Load and limits

All fixtures contain 780 records across 17 repositories. The coordinator fixture has 160 active records and 70 synthetic native conversations, with reconciliation every seven writes. The handler fixture has 70 active records and synthetic busy observations. The socket/CLI fixture runs the actual daemon background loops, has 160 active records, updates 70 observations per batch, and runs a real CLI subprocess against its private socket. Four busy goroutines saturate four Go scheduler CPUs in that run. Its CLI is the fixture's test executable running the real command entrypoint.

Every fixture commits durable events on a 14 Hz ticker. The measured before/after coordinator runs committed 638/523 events, the handler runs 1021/577, and the socket/CLI runs 1910/334. Run lengths differ because reads got faster. Writer errors fail the tests. Observation batches also run alongside those event writes.

Coordinator maximum commit durations were 19.67 ms before and 18.09 ms after. Maximum reconciliation passes, including their domain-lock wait, were 39.96 ms and 35.94 ms. Those passes did not overrun their 500 ms load interval. The socket run additionally exercises the normal import, external inspection and blocker loops; their individual pass durations are not instrumented by this test.

These fixtures do **not** reproduce the operator's 2.36 GB database, full disk/swap pressure, 160 materialized Git slots or 70 real runtime-host processes. They use synthetic observation load instead. The reported 6–10 second stall did not occur naturally in this environment, and its exact production lock holder remains unproven.

## Why the old deadlines did not bound reads

The baseline block profile contains waits from `Server.actionabilitySnapshot` through `ExternalObserver.ReconcileActionability`, `Database.UpdateProjections`, and bbolt's `beginRWTx`. Across the pressured socket run, the snapshot path accumulated 251 ms of blocking; reconciliation's update path accounted for 138 ms. These cumulative values do not explain a production six-second sample. They do identify write-transaction and mutex waits on the read path.

`TestRefreshMutexWaitOutlivesDeadline` holds the domain mutex past a request deadline and verifies that the freshness path cannot return until the mutex is released. Context timeouts do not interrupt `sync.Mutex.Lock`. `TestProjectedRankingDoesNotWaitForRefreshOrWriter` holds both that mutex and an open bbolt write transaction and verifies that projected ranking still returns within 500 ms without writing events. This removes those waits from ordinary lists rather than starting uncancellable refresh goroutines on their behalf. Bbolt read transactions can still be delayed by mmap growth or the OS; this change does not claim otherwise.

`TestJobListDoesNotWaitForPersistence` similarly holds both job locks while listing, and checks that callers receive independent clones. Ordinary lists no longer wait for job-summary fsync through those locks.

## Reproduce

Run inside a private HOME/XDG tree with the existing isolated TestMain guards intact. Use a baseline archive with the same measurement tests for comparison. The baseline coordinator test calls `actionabilitySnapshot`; the changed version calls `projectedActionabilitySnapshot`.

```sh
go test ./internal/coordinator -run '^TestListProjectionLoad$' -count=1 -v \
  -cpuprofile=/tmp/list.cpu -mutexprofile=/tmp/list.mutex -blockprofile=/tmp/list.block \
  -args -list-load

go test ./internal/daemonapi -run '^TestListItemsLoad$' -count=1 -v \
  -args -list-load

go test ./internal/daemonapi -run '^TestListCLIUnderLoad$' -count=1 -v \
  -cpuprofile=/tmp/list-cli.cpu -mutexprofile=/tmp/list-cli.mutex -blockprofile=/tmp/list-cli.block \
  -args -list-cli-load -list-pressure
```

The profiles and raw logs for this run were kept in `/tmp/wi-list-private`, with separate before/after names. Normal `go test ./...` skips the long measurement tests.

## Validation

- `go test ./...`, including the real-binary CLI suite.
- `go test -race ./internal/coordinator ./internal/daemonapi ./internal/cli`.
- Buf lint and API regeneration through `scripts/generate-api`.
- Private `scripts/install-local` build, private-binary version/list smoke test, then shutdown of that private daemon.
- Regression coverage for explicit-only inspection, response-only rendering, visibility-safe capacity, registry names, request-snapshot ownership lookups, job persistence contention and refresh/write contention.
