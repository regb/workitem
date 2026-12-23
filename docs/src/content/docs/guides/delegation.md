---
title: Delegate work
description: Hand off a bounded task without relying on the current conversation.
---

A useful handoff states the problem, evidence, constraints, and completion criteria. Keep it small enough to review as one result. These examples assume current item context; outside an item, add a registered `--repo NAME`.

## Create and delegate

```bash
wi new --desc-file audit.md --start --agent-mode headless \
  --title "Check dependency license changes"
```

Wi stores the description, activates the item, materializes a workspace, starts an unattached agent, and sends the configured startup message asking the agent to read `wi show`. The daemon does the starting as a job, so it finishes even if the command is interrupted.

Omit `--agent-mode headless` for an unattached TUI you can enter with `wi switch`. `--prompt TEXT` overrides only the startup message, not the description. Resume never sends it again once the agent has it.

## Merge a delegation back into its parent

An agent-created item in the same repository defaults to the delegating item as its upstream. It starts from and merges back into that item's branch. An explicit `--upstream` wins; pass `--no-upstream` for independent follow-up work that should start from and merge into the integration branch. Items created by a person, and delegations in another repository, default to the integration branch. Ownership and upstream remain separate after creation.

```bash
wi new --title "Parser changes" --desc-file parser.md --upstream orchestrator
```

When run by the orchestrator's agent, the explicit `--upstream orchestrator` above can be omitted. This child starts at the orchestrator item's branch head, or its immutable starting commit if it is still a backlog item without a branch. You can plan both in the backlog; start the orchestrator before merging into it. `wi merge --item parser-changes` merges into that branch; merging the orchestrator later brings the combined work into its own upstream. An explicit `--base` overrides the starting commit without changing the merge destination. The orchestrator's agent can merge its child into itself without an integration-branch grant. To merge its own combined work into integration, it still needs that grant or a merge request for its owner.

`wi edit --upstream ITEM-OR-BRANCH` changes the destination, and `--no-upstream` restores the integration-branch default. Taking ownership with `wi edit --owner me` leaves it unchanged. If the upstream item closes, choose another upstream before merging. See [Merge completed work](../merging/).

For a reviewed delegation, create a separate sibling reviewer with message access to the author and merge with `--approved --by REVIEWER`. The author cannot satisfy approval by creating its own reviewer delegation, even with a different label. Without `--by`, reviewers in the author's item-owner tree below the merger do not count. See [Require review approval](../merging/#require-review-approval).

## Capture now, start later

```bash
wi new --desc-file handoff.md --title "Fix stale runtime ownership"
wi start fix-stale-runtime-ownership
```

Existing-item `start` starts the agent without sending a prompt. Ask the agent to read `wi show` in the TUI, or send that instruction with `wi send`.

## Prompt-only questions

Descriptions are optional for a one-off question:

```bash
wi new --title "Investigate token refresh hangs" --start \
  --prompt "Why does token refresh sometimes hang?"
```

The prompt goes to the conversation; no description or title is inferred from it. The optional [tmux popup](../tmux/#create-from-a-prompt-popup) generates a title externally before invoking Wi.

## Corrections and separate follow-ups

```bash
wi send --follow-up --item fix-stale-runtime-ownership \
  "Also test PID reuse and report the focused test command."
wi agent monitor --content --item fix-stale-runtime-ownership
```

`--follow-up` waits for the current run to settle; `--file` accepts multiline feedback. Delivery confirms handoff, not completion.

Keep corrections within the original objective in this item. File independent discoveries as new backlog items, then finish and close the original rather than growing it indefinitely.

## When an agent delegates

An agent delegates the same way, with `wi new`. The item it creates is owned by its own item: it starts from that item's branch, merges back into it, and reports to its agent rather than to you.

```bash
wi list --delegated-by orchestrator      # what an item delegated
wi send parser-changes --wait "Do the checks pass?"
wi edit --owner me --item parser-changes # take a delegation over
```

The orchestrating agent is told when a delegation answers or asks a question, merges its work into its own branch, and closes it. You see one item working until the whole tree settles, and review the combined result. [Ownership and access](../../concepts/access/) explains notices, messages between agents, and what each agent is allowed to do.
