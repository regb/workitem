# Daemon API tests under load

Investigated on the development Mac from main `45b433a`, in item
`01M8J25BFKCZ1A9T2R3G3H5G29`. No shared binary or live daemon was changed.

## What failed

An unmodified whole-package run failed in 90.780s:

- `TestNoticesWaitForTheAskerAndStayCurrent` did not receive its first notice.
- `TestNoticesTravelUpTheOwnershipTree` did not receive the middle item's
  notice of its child's turn.
- `TestAgentsFailedStartIsAnAgentProblem` did not finish its failed-start job.
- Follow-up outcome recording logged revision conflicts, including expected
  revision 22 versus current 23, and 38 versus 39.

Earlier reports also showed runtime readiness, history and merge deadlines.
The suite defaulted to 14 parallel tests on this machine. These are not
14 small in-process tests: each fixture runs a daemon with background
observation, Git commands, and sometimes several runtime hosts and drivers.
On macOS, live process ownership inspection also invokes `ps`. Parallel
package execution adds more of the same work. Increasing delivery or readiness
deadlines would leave that oversubscription in place.

## Changes

The daemonapi package now defaults to at most four parallel tests. Tests
remain parallel, and an explicit `-parallel` overrides the default for stress
experiments. No per-operation readiness, notice, history, merge or job deadline
was increased. The first bounded package run passed in 74.788s.

Fixture teardown previously enumerated agents through `ListItems` with no
owner filter. That is an attention view which intentionally omits delegated
items. Their runtime hosts survived teardown. Inspection found hundreds of
old isolated `daemonapi.test agent exec` processes, and a bounded package run
still left five more. Cleanup now enumerates the fixture coordinator's complete
manifest list and reports list/stop errors instead of ignoring them.
`TestFixtureStopsDelegatedAgents` checks that a delegated runtime's original
process identity is gone after fixture teardown. This fixes one leak, not all
teardown races: 14 hosts from the final ten-repeat campaign remained after the
test process exited. The remaining cleanup issue is filed separately as
`01M8QD31CJZZ55XCZKQW3F14Y1`. Existing unrelated processes were not killed.

The revision conflicts were a real daemon race, not a short timeout. API item
locks serialize API mutations, but do not exclude coordinator event appends or
blocker sweeps. Blocker automation also ran outside those API locks. Reading a
canonical revision and then committing can therefore conflict even when the
client did not supply a revision fence. Sending a follow-up can itself advance
the item's revision before its outcome is recorded. A failed recording left
it pending for another sweep. Message receipts prevent a second delivery, but
the next sweep can classify the already-sent follow-up as dropped because the
item was prompted in the meantime.

Internal blocker commands and API commands without a client-supplied revision
now retry a rejected commit against the current canonical revision. Only a
classified stale-revision error is retried. The command intent, ID and origin
are retained; delivery and other external effects are not repeated. Context
cancellation ends retries. Explicit client revision fences still fail stale
requests. `TestFollowUpOutcomeSurvivesARevisionChange` forces the stale-outcome
interleaving and checks that recording succeeds without overwriting an
intervening title edit.

## Validation

The process-isolation TestMain remains in use. Builds are private through
`scripts/install-local`.

- Both new regression tests passed three repetitions, 10.018s.
- Both new regressions and `TestAgentsFollowUpsAndUsageLimits` passed three
  repetitions under the race detector, 126.501s.
- `go test ./internal/daemonapi -count=10 -timeout=30m -json` passed in
  905.333s. All 95 top-level tests passed ten times, with zero failed tests
  and zero revision-conflict diagnostics. Output was recorded in
  `/tmp/wi-timing-final-ten.json`.
- Two full-suite runs passed daemonapi under concurrent package load, in
  145.105s and 132.708s. Neither full suite passed overall, because of the
  unrelated failures described below. The second run failed only the Claude
  package, not Git. Outputs were recorded in `/tmp/wi-timing-full.log` and
  `/tmp/wi-timing-final-full.log`.

The ten-repeat campaign uses `-timeout=30m` for the aggregate Go test process:
ten package runs exceed Go's default ten-minute aggregate limit. This does not
change any test assertion deadline or daemon timeout.

A full-suite run passed daemonapi in 145.105s while other packages ran, but the
suite failed outside this package. Seven Claude tmux tests fail immediately
with process-group ownership errors or an unexpected pipe count. A Git test
also raced TempDir cleanup in `.git/objects`; that Git package passed on retry.
The Claude failures reproduced in a separate package run. These are filed
separately as `01M8QC2HX30GX2YCZDPKG0M1AF`, not fixed in this timing change.
