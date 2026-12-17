# Code review and merge

Wi owns the review workflow: retained code revisions, discussion, verdicts, merge requests and merge. Clients use `ReviewService` and `RepositoryService.IntegrateItem` through generated clients. Application use cases compose Git and coordinator operations; the coordinator is the sole writer of review records. The browser panel is described in [Item code panel](code-review.md).

## Records and identity

Each item has one review record holding:

- revisions `r1`, `r2`, ...: captured code snapshots;
- threads `t1`, ... made of messages `m1`, ...;
- drafts `d1`, ...: unpublished reviewer comments;
- rounds `q1`, ...: published batches of drafts;
- decisions `a1`, ...: verdicts (`approve`, `request_changes`, `withdraw_approval`), merge requests and their withdrawals;
- merge records, capture gaps, and receipts of recent operations.

Identities are scoped to the item and never restart, including after a merge. Release, slot reuse, close and reopen keep the record.

A revision stores its snapshot commit and tree, the observed HEAD, the observed branch or a detached flag, its base, its trigger (`settled`, `manual`, `reply`, `merge`), and the paths excluded from it. A capture takes a new revision only when its content, the snapshot's files and exclusions whatever HEAD the checkout is on, differs from the latest revision's. Otherwise it names the latest revision, or among consecutive revisions with the same content the latest one that has a verdict; a settled turn that changed nothing records nothing.

A revision's base is the merge base of the observed HEAD and the item's upstream branch, or of the request's target when the capture belongs to a merge request. An upstream item without a branch yet contributes its created-from commit. A merge sets the record's base to its result. The item's immutable created-from commit is not involved and does not change.

Comparisons resolve these stored endpoints, never a moving branch: a revision against its base, or against another revision of the item. File reads carry the comparison version and fail with `ABORTED` when it differs. Historical reads need no checkout.

## Capture

A capture observes the item's claimed checkout and produces a snapshot commit whose tree is the complete working content and whose only parent is the observed HEAD.

- It uses a scratch index. HEAD, branches, the real index, the stash and working files are untouched. Hooks, filters and fsmonitor are not run.
- Tracked files and non-ignored untracked files are included. Limits are 8 MiB per file, 64 MiB of changed content, and 20,000 paths. A path over a limit or of an unsupported kind, and an untracked attachment copy, is listed as an exclusion; exclusions never make a revision unusable.
- The checkout is scanned before and after writing. Movement of HEAD, branch or content during the scan rejects the capture.
- The claim ID and generation are checked before the Git work and again when the revision is recorded. A stale claim fails with `ABORTED`.
- A capture follows the checkout as it is, including another branch or a detached HEAD, and records what it saw. This does not change the item's branch specification; merge still requires the item's branch.
- For a clone slot, a capture is also an export of the slot to the store.

Captures happen:

- after each accepted, non-duplicate `agent.settled` event, for every driver and runtime mode;
- on `wi review checkpoint`;
- on `wi review reply --capture`;
- on `wi merge --request`;
- at the start of every `wi merge`.

One capture runs per item under a per-item capture lock. Settlements arriving during a capture coalesce into one rerun; items capture independently. The Git work holds neither the item-operation lock nor the controller lease; only the final record write takes the item-operation lock. Capture never holds input, changes agent status, or affects control admission.

`ItemObservation.capturing` travels with `GetItem` and `ListItems`; `wi review capture-status` prints that observation. A capturing item counts as working in the attention view. A merge is refused while a capture is in progress.

After a settlement, an item without a checkout is skipped silently. Any other failure records a capture gap with its reason and affects nothing else. Captures are best-effort observations: native continuations, background work and external writers can race them.

## Discussion

A draft is anchored to a revision, optionally compared from another revision, and optionally to a path, an old or new side, and a line range. The anchor is validated against the stored file and keeps its content digest. Anchors do not move when code changes.

A round publishes an exact list of draft IDs on one comparison. In one transaction it consumes those drafts, appends their messages to new or existing threads, records the round, and records a verdict on the same revision. Every round carries a verdict; its message is the round's summary. `wi review resolve|reopen|withdraw tN` saves a resolution draft and publishes it as a round, so it needs a verdict too.

Thread status is `open`, `addressed`, `resolved` or `withdrawn`. Only a published reviewer message resolves, reopens or withdraws a thread. A reply marked addressed is evidence at a revision, not resolution. Replies form a validated batch of 1 to 256, one per thread, and cannot target a withdrawn thread. `wi review reply --capture` records a new revision and the whole batch together.

Verdicts can also be recorded alone with `wi review approve|request-changes|withdraw-approval rN`. A verdict belongs to one revision. A revision with new content carries none, with one exception, as Gerrit copies votes across a trivial rebase: when a new revision's base differs from the latest revision's, wi replays the latest revision's change onto the new base with a three-way merge, and when that is clean and gives exactly the new revision's files, each reviewer's standing verdict is copied onto it, naming the revision it was given on (`carried_from_revision_id`). Requests for changes carry as approvals do.

Each reviewer's latest verdict on a revision is their standing verdict. `ItemObservation.review` reports, for active items, the latest revision that has standing verdicts, who gave them, and whether the item changed since; `wi show`, `wi list` and the web render it.

The item's own agent cannot give a verdict on its work and cannot publish rounds on it. It replies to threads and requests merges.

Mutating operations take an operation ID. A retry with the same ID and input returns the original result without capturing again; the same ID with different input is refused. The record keeps the latest 200 receipts. A retry older than that is refused from the coordinator's command history rather than applied twice.

## Merge requests

`wi merge --request` captures the current checkout and records a request on the resulting revision, with the requester, the resolved target, the proposed message (default: item title) and the merge mode. `wi review request-review` records the same thing for the default target.

The outstanding request is the latest one that is neither withdrawn nor consumed by a merge. A newer request replaces an older one. `wi merge --withdraw` withdraws it; only the requester or someone with manage on the item may.

A request is outdated when checkout content differs from its revision. Listings compare the request's tree with the latest captured revision's tree; a merge attempt compares it with a fresh snapshot of the checkout. Capturing an identical revision does not outdate it.

A request is conflicting when a trial integration of its revision into its target fails. The daemon reruns the trial for outstanding requests after a merge moves their target and after a repository sync, without touching refs or checkouts. The flag clears when a later trial is clean.

## Merge

`wi merge` is `RepositoryService.IntegrateItem`, run as a daemon job. Integration happens in the repository store. No checkout is rebased, and merge never resolves conflicts.

Defaults: an outstanding request that is not outdated supplies the revision, target, message and mode unless the caller gives them. `--revision rN` merges exactly that snapshot and is refused when checkout content differs from it. Otherwise the fresh capture is the input. The target is `--target`, else the item's recorded upstream, else the repository's integration branch.

Steps:

1. Refuse when a capture is in progress or the agent is running a turn. An idle online agent does not hold a merge back and is not stopped. The item's own agent may merge from inside its turn.
2. Refresh a clone slot from the store. Capture the merge input (trigger `merge`). The checkout must be on the item's branch, with no Git operation in progress and no unmerged entries.
3. When the target is the integration branch with a configured upstream, synchronize it first; `--local` skips this. Take the repository integration lock.
4. Resolve the target tip. An integration branch checked out in a worktree is refused, as is a target checked out in a worktree Wi does not manage. A target checked out in another item's slot locks that item without waiting.
5. Check approval requirements and, when the caller relies on a request, that the request still matches this revision and target.
6. Build the result in the store from the snapshot, its base and the target tip:
   - squash (default): a three-way merge of trees, then one commit with the target tip as its only parent and the chosen message. Work already contained in the target produces no commit.
   - `--rebase`: replay each commit of the item's linear series onto the target, then the uncommitted content as one more commit. Commits already based on the target keep their identity; commits that become empty are dropped. Merge commits in the series are refused.
   - A conflict fails the merge with the affected files and up to ten target commits since the revision base. No ref or checkout changed, and nothing was committed. A clone slot is refreshed so its agent can rebase.
7. Refuse when ignored files or attachment copies in the source checkout overlap the incoming paths, or when the checkout holds changes that were excluded from the snapshot.
8. Commit uncommitted checkout work on the item branch as `wi: uncommitted changes at merge`, leaving attachment copies out. The committed content must equal the captured input. Then refuse when a managed target checkout's dirty or ignored paths overlap the incoming update.
9. Publish both refs in one compare-and-swap transaction: the item branch from its current tip and the target from its fenced tip, both to the result. A concurrent change to either fails the publication.
10. Record the merge: input revision, actor, result commit and tree, target ref, target tips before and after, and whether the merged patch differs from the reviewed one. A matching request is consumed. No verdict is recorded. The result becomes the record's base.
11. Update the source checkout's index and files to the result with a two-tree update that refuses overlapping concurrent edits; a clone slot imports instead. Update a managed target checkout the same way and append `checkout.updated_by_merge` to its item.

The snapshot commit is never an ancestor of anything published. The result's patch against the old target tip is compared with the reviewed patch (revision against its base); a difference is recorded as `not_what_was_reviewed` and reported as a warning.

Unresolved threads and unpublished drafts produce warnings, not refusals. Merge neither pushes nor closes the item.

Steps that succeeded stay when a later one fails: an upstream sync, the commit of step 8, the publication of step 9. After publication nothing is rolled back or replayed; the job reports a partial outcome naming the completed steps.

## Approval

Verdicts are informational by default. They never block close, and they never block a merge unless the merger asks.

`wi merge --approved` requires approval of the revision being merged, so it needs a known revision: the outstanding request's or `--revision rN`. Each reviewer's latest verdict on that revision counts. The merge is refused when any counted reviewer's latest verdict is `request_changes`, or when no counted reviewer's is `approve`. The check runs under the item-operation lock that verdict mutations also take, held through ref publication.

Reviewers that do not count, either way:

- the source item's own agent and its transitive delegations;
- without `--by`, also every item owner between the source and the merger, and their transitive delegations.

People are never excluded. Labels play no part.

`--by REVIEWER` (repeatable, implies `--approved`) requires an approve from each named reviewer instead of from anyone. It lifts the second exclusion, so a merger can name a sibling it delegated. Naming the source or one of its delegations is refused. A `request_changes` from any other counted reviewer still blocks.

## Notices

Notices are written by wi and state facts. A receiver is not told about what its own agent did. A notice for a busy agent is held and joined with others of its kind until the turn ends.

- Verdict: recording a verdict, alone or with a round, tells the author's agent and, when the item's owner is an item, the owner's agent. The text names the reviewer, item, revision and summary; thread bodies are not copied. Approve and withdrawal reach only running agents. `request_changes` may start the author's stopped agent headless; it never starts an owner. A reused retry sends nothing.
- Merge request: a delegated item's request is held for its owner's agent and delivered once the requesting turn has settled, if the request is still outstanding, current and not conflicting. Person-owned items show the request on the item instead.
- Conflict: when an outstanding request becomes conflicting, its item's agent is told the files and target commits.
- Merged: the source item's running agent is told the revision, target and commit.
- `wi review notify qN` sends a generic reminder for a round to a running agent it can control without displacing a controller, as a prompt or a follow-up, and records notified-at and the command ID on the round. It starts nothing and retries nothing.

## Access

Review uses the ordinary API with the caller's credential. Levels are per item (`internal/daemonapi/access.go`):

- view: read revisions, comparisons, files, threads, drafts and verdicts;
- message: capture, save and delete drafts, publish rounds, reply, record verdicts and merge requests, notify.

Merging needs write on the resolved target: the target item when the branch belongs to one, otherwise the branch. On the source it needs one of: being the source's own agent; an outstanding request for this revision and target that is neither outdated nor conflicting; or write on the source. An item's own agent refused on the target is told to request the merge instead.

## Storage

Review records are canonical item data in the coordinator's top-level `review_records` bbolt bucket, one versioned JSON record per item. They are not a projection and cannot be rebuilt from events. Each write is fenced by the record version and commits with a compact `review.*` event in the same transaction. Events carry identities only; bodies stay in the record.

Git holds code only. Each revision's snapshot is pinned by a create-only ref:

```text
refs/wi/review/<item>/snapshots/<id>
```

The ref is created before the revision is recorded, so a failed record write can leave an unrecorded ref. It is harmless and nothing reconciles it.

Deleting an item removes its review record in the deletion transaction, then deletes its snapshot refs. A failure to delete refs is reported as a partial outcome; the item stays deleted.

## Commands

```sh
wi review revisions --json
wi review checkpoint --capture-id observation-1
wi review diff r1 r2 --patch
wi review comment --revision r2 --path src/example.go --line 20 -m 'Check this case'
wi review publish --revision r2 --drafts d1 --verdict request-changes --summary 'Check this case'
wi review threads --unresolved --json
wi review reply --capture --stdin --operation-id fixes
wi review resolve t1 --revision r3 --verdict approve --summary 'Fix verified'
wi review verdict r3
wi review notify q1
wi merge --request --message 'Reviewed result'
wi merge --item ITEM --approved
wi merge --rebase
```
