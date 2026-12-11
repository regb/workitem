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

The monitor follows the reply being written, shared reasoning, tool calls and activity while the agent works; it keeps nothing. The TUI, or the conversation in `wi web`, provides the full conversation.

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
