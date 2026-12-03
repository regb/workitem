# REVIEW.md

What to report when reviewing a change in this repo. Project context, the core
model and the architectural rules are in [AGENTS.md](AGENTS.md).

## What counts as a failure

- **Code**: it behaves wrongly on the state a real daemon has: stale or absent
  observations, interrupted jobs, concurrent requests, a closed or reopened
  item, an agent that is busy, stopped or of another build.
- **Access**: a call reachable by an item's agent that its level does not
  allow, a new procedure missing from `internal/daemonapi/access.go` or
  `procedures.go`, a grant an agent could make beyond its delegations, or an
  action recorded without its actor, user and cause. Always Important.
- **API contract** (`proto/`): a field renumbered, retyped or reused, a
  removed field not `reserved`, a change to `gen/` or `web/src/gen/` that
  regeneration would not produce, or `--json` output that is not the API's
  JSON.
- **Architecture**: a client importing use-case, adapter or storage packages;
  a lower layer invoking a use case; a workspace primitive starting a terminal
  or agent; attention choosing an access mechanism. See AGENTS.md.
- **Persistence**: a structured write outside the coordinator and item locks,
  an edit to append-only event history, malformed or interrupted state that is
  not handled, or a path that can escape its root.
- **Partial outcomes**: a durable step silently rolled back, or not reported,
  when a later step fails.
- **Docs** (`docs/`, help text, comments): the code is the source of truth.
  Flag docs that contradict the code, and docs that restate details the code
  answers. `README.md`, `AGENTS.md` and `skills/**/SKILL.md` change only when
  the operator asked: flag an unrequested edit, and a change that makes them
  inaccurate without saying so.
- **Tests**: they pass without testing anything, need a live tmux server,
  coding agent or the operator's daemon, launch processes without
  `testutil.RunIsolatedTests`, or pin implementation details instead of
  behavior. Flag tests that only lengthen a timeout to hide a race.
- **Agent prompts and skills**: they contradict each other, the CLI help, or
  the access rules they describe.

## Reporting

- Every finding gives a file and line and the concrete input or state that
  triggers it. Never guess behavior from a name.
- At most 3 nits.
- Start the summary with the count by severity, e.g. `2 Important, 1 Nit`. If
  there is nothing to fix, say `No issues found`.
- Record the outcome as a verdict on the revision you reviewed: approve, or
  request changes with the summary.

## Skip

- Generated code: `gen/`, `web/src/gen/`. Only check that it matches its
  `proto/` source.
- Lockfiles: `go.sum`, `flake.lock`, `web/package-lock.json`,
  `docs/package-lock.json`. Only flag obvious
  merge damage.
- Built web assets: `internal/web/dist/`.
- Design notes under `docs/design/` and `docs/internal/`: comment only on
  factual errors about the current code.
