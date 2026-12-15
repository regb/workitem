---
title: Review agent work
description: Verify a task's result, request corrections, and finish it.
---

An idle agent is waiting for input, not necessarily finished or correct. Review against the task's completion criteria.

## Read the result

```bash
wi agent status add-api-retries
wi agent monitor --content --item add-api-retries
wi switch add-api-retries
```

The monitor follows the reply being written, shared reasoning, tool calls and activity while the agent works; it keeps nothing. The TUI provides the full conversation.

## Inspect the checkout

```bash
wi workspace status add-api-retries
```

In the reported checkout, use Git and the project's checks:

```bash
git status --short
git diff
go test ./...
```

Choose checks appropriate to the repository. Review the actual diff and output, not just the agent's claim that tests passed.

## Revisions

A review revision (`r1`, `r2`, …) freezes the checkout as it was: a snapshot commit whose parent is the HEAD the checkout was on, and whose tree is the working tree, uncommitted files included, less the files it lists as excluded with why (an item's attachments, an oversized or unsupported file, files past the snapshot's size limit). It lives under a private ref and never moves the branch, the index or the stash. Diffing the snapshot against its parent shows what was uncommitted when it was taken. Comments, verdicts and merges name a revision, so they always refer to the code as it was then.

Revisions are captured:

- after every turn the agent's driver reports settled, while the item is active with a checkout (`settled`); a capture that fails is recorded as a gap, listed with the revisions (`wi review revisions --json`, and in the web's Change header);
- on demand, with `wi review checkpoint` or Capture in the web (`manual`), to review the checkout as it is now or mark a point to compare against later;
- with an agent's replies to review threads, `wi review reply --capture` (`reply`), so its claim to have addressed a thread points at the code it changed;
- by `wi merge --request` (`manual`), whose request names the revision it captured;
- by every merge (`merge`), which compares it with the revision being merged.

A capture takes a new revision only when the content differs from the latest revision's. Content means the snapshot's files and its exclusions, whatever HEAD the checkout is on, so committing what was uncommitted changes nothing. A settled turn that changed nothing records no revision; a checkpoint, request, reply or merge with no change names the latest revision instead, and `wi review checkpoint` says it was unchanged (`unchanged` in its JSON). When several consecutive revisions hold the same content, the latest one with a verdict is named, so a review is not lost to a copy. `reused` in a capture's result means a retry of the same capture.

So after a review approves `rN`, `wi merge --approved` or `wi merge --request` with nothing changed lands or requests `rN` itself; see [Require review approval](../merging/#require-review-approval).

## Request corrections

```bash
wi send --item add-api-retries \
  "Fix the retry test's final-timeout case, rerun it, and report the result."
```

Use `--file review.md` for longer feedback. Add `--follow-up` to wait for a busy run to settle; otherwise input uses steering semantics.

Keep corrections within this task. File independent improvements as separate items instead of expanding its objective. Use `wi wait` for an external dependency, or `shelve` to return work to backlog; see [Lifecycle](../../concepts/lifecycle/).

## Review verdict notices

Recording `approve`, `request_changes`, or `withdraw_approval`, either directly or when publishing a review round, sends a wi notice to the author's agent and to its owner when the owner is an item. The notice identifies the reviewer, item and revision, and includes the review summary. It reports a fact, not instructions in the reviewer's name. A receiver does not hear notices for verdicts its own agent caused.

Busy agents receive joined verdict notices after their turn ends. Approval and withdrawal notices go only to running agents. A changes request may start a stopped author's agent in headless mode, but never starts a stopped owner. It tells the author to read and address the threads, reply with evidence, and request the merge again. Thread bodies stay in the review records rather than being copied into chat. Retrying the same review operation does not send another verdict notice.

`wi review notify` explicitly resends the round's generic feedback reminder to a running agent. It does not start an agent and is separate from automatic verdict notices.

## Finish

Commit intended changes and ensure the checkout is clean:

```bash
wi merge --item add-api-retries
wi close add-api-retries
```

Merge uses the registered integration branch but does not push or close. Closing preserves the description and conversation while removing the item from active work. A completed item is history, not a permanent place to send new tasks.
