---
title: wi documentation
description: One work item is the issue, the change, the agent conversation and the review.
---

`wi` runs AI-assisted development as work items. A work item is one bounded task, and one record of everything that task needs:

| Part | What the item holds | Usually kept in |
| --- | --- | --- |
| Issue | Title, description, labels, state, notes, attachments, history | An issue tracker |
| Change | Its own branch, from a recorded commit, in a managed checkout | A Git worktree you set up by hand |
| Conversation | The agent working on it, resumable across restarts | An agent session in some terminal |
| Review | Captured revisions, comment threads, verdicts, the merge request and the merge | A code review tool |

## Why one record

Agents make work cheap to start and hard to keep track of. Ten tasks in flight are ten conversations, ten branches and ten review states, and the links between them live in your head.

In `wi` those links are the item:

- **Starting an issue starts the work.** The agent gets a checkout on the item's branch and reads the item's description. Nothing is copied between tools.
- **A finished turn is a revision to review.** `wi` snapshots the checkout when the agent stops. You comment on that revision, and the agent that wrote it receives the review in the same conversation.
- **Merging is recorded on the item**, with the revision that went in and who merged it. Later, the item answers why a change exists: the task, the conversation that produced it, and the review it passed.
- **`wi` knows which item needs you.** An idle agent, a question, a merge to perform, an access request or a problem puts an item in the [attention](concepts/attention/) queue; busy and waiting items stay out of it.

## Items work together

An item's agent can file other items and delegate to them. A delegation branches from its parent's work and merges back into it, the parent's agent is told when it answers, and agents ask each other questions with `wi send --wait`. See [Delegate work](guides/delegation/).

This is safe to leave running because an agent is never you. Each agent calls `wi` with its own credential and acts as its item: it works in its own checkout and manages what it delegated. Reading another item, messaging it, or merging into an integration branch takes a grant, and by default an agent asks for a merge and its owner performs it. Agents can also run in a sandbox, container or VM that reaches only their own clone. See [Ownership and access](concepts/access/).

## One local daemon

A daemon on your machine owns the items, the Git stores, the checkouts and the agents, and runs every operation. The `wi` command, the tmux integration and the browser client (`wi web`) are clients of its [API](reference/api/), so they show the same state and none is required. Agents are the ones you already use: Pi, Claude Code, Codex or Antigravity, in their own terminal interface or headless.

## A first item

```bash
wi repo add project --from /path/to/repository
wi new --title "Add request retries" --repo project --desc-file task.md --start
wi list                               # what needs you
wi switch add-request-retries         # enter the agent's terminal
wi review diff --item add-request-retries
wi merge --item add-request-retries
wi close add-request-retries
```

Follow [Installation](getting-started/installation/) and the [Quick start](getting-started/quick-start/) for the full walkthrough.

## Where to read next

- [Work items](concepts/work-items/) and [Lifecycle](concepts/lifecycle/): the record and its states.
- [Repositories](concepts/repositories/), [Workspaces](concepts/workspaces/) and [Agents](concepts/agents/): the resources an active item holds.
- [Ownership and access](concepts/access/): who owns an item and what agents may do.
- [Everyday workflow](guides/everyday-workflow/), [Delegate work](guides/delegation/), [Review agent work](guides/review-and-follow-up/) and [Merge completed work](guides/merging/): the loop from capture to close.
- [Command map](reference/commands/), [Configuration](reference/configuration/) and [Troubleshooting](reference/troubleshooting/): operation and diagnosis.
