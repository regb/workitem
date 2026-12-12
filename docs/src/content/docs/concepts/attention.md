---
title: Attention
description: Understand how wi identifies work that needs a human decision.
---

Attention answers a practical question: which active item should you inspect next?

An item needs attention when it is `active` and it asks something concrete of you (an [action](#actions)), or its agent is idle, neither agent nor worktree observation reports a problem, and it is not [waiting](../lifecycle/#waiting). Busy work appears in progress. So does an idle agent waiting on background work it started, such as a background command or subagent, which re-activates the agent when it completes: the agent's reason says how many tasks it waits on. Only work started by the running agent process counts, since it ends with that process.

The daemon decides an agent's status in one place, and every client shows that status. An agent is busy only on evidence of work:
- **Live events.** The agent's live events report a turn in progress.
- **Starting.** A job is starting it, for example setting up its checkout. Its reason says `starting the agent` and the job's phase.
- **Coming up.** It is coming up and has written nothing yet, for at most three minutes. After that, or as soon as it reports itself ready, a running agent that has written nothing is idle, waiting for its first message.
- **An unfinished turn.** Without live events, its conversation shows an unfinished turn with activity in the last ten minutes, or ends on a tool call still waiting for its result, since a long test run can work quietly.

An unfinished turn that has been quiet for longer is a problem, since the agent may have stopped without finishing, so the item needs attention instead of reading busy forever.

## State in the daemon, ranking in clients

The daemon keeps the facts attention works from: each item's activity (when you last prompted it, when the agent last completed, read, unread, deferred), whether a response is unread, its blockers, the latest agent and worktree observations, the item's pending [actions](#actions), and whether it **needs attention**: for an action; for an idle agent waiting for input, unless it is still working; or for a problem. It also keeps ranking knobs that people or automation set on an item: `priority` (higher first), `pinned`, and `snoozed_until`.

The built-in ranking is the attention order of `ItemService.ListItems`: it sets each item's `attention_group` (`NEEDS_ATTENTION`, `WORKING`, `WAITING`, `BACKLOG` or `CLOSED`) and orders the items within each group. `wi list`, `wi next`, the picker and the web dashboard use it. Any client may instead read the same state and rank items its own way, to suit its medium or its user. Customization works through that state, never through code inside the daemon: automation such as automatic deferral is a client that watches the [change feed](../../reference/api/#conventions) and updates the knobs.

## Three tiers

| Tier | Contents | How it is used |
| --- | --- | --- |
| Queue (NEEDS ATTENTION) | Active items with an [action](#actions), and idle items that are not waiting | Ranked; `wi next` walks it |
| WAITING | Active items with an open blocker and no action | Outside any ranking; review it periodically, like a GTD waiting-for list |
| Backlog | Items holding no resources | Started deliberately |

Defer and waiting are different tools. Defer means "later, among things I can act on now" and only reorders the queue; your next prompt clears it. Waiting means "not actionable until something happens" and removes the item from the queue. A one-day snooze is `wi wait --until 1d`, not a defer.

## Actions

Two kinds of item need attention. Some ask something concrete of you, an **action**; others have an idle agent waiting for input, which is no action and shows nothing extra on the item's row. Every item has one list of actions, `observation.actions` in the API, and every client shows them the same way:

| Action | When | `wi list` | Web dashboard | Done with |
| --- | --- | --- | --- | --- |
| `reply` | An agent's reply you have not read, once it stopped working | bold title (`unread` without color) | unread dot | reading it, `wi attention read` |
| `merge` | A merge request (`wi merge --request`) that is current and merges cleanly, on an item you own | `ready to merge` | Merge chip | `wi merge --item` |
| `question` | A question the agent paused its turn on | `question` | Answer chip, which opens the conversation at the question | `wi agent answer --item` |
| `access` | Access the item's agent was refused on another item, on an item you own | `access request` | Allow chip: for an hour, always, or dismiss | `wi access grant`, `wi access dismiss` |

`wi show` lists an item's actions, each with the command that performs it. Each action says when it was asked (`since`), in one line what is asked (`summary`), and what it is about (`ref`: the merge request's revision, the item access is asked on). A delegation's merge requests and refusals are its owner's agent's to handle, as notices, so they are no action of the delegation. Access requests are kept across daemon restarts until granted, dismissed, or either item closes.

**Waiting rule.** Every action overrides a wait or a snooze: an item waiting on a blocker, or snoozed, that asks something of you is back in NEEDS ATTENTION until the action is done, then returns to WAITING. An idle agent never overrides a wait, and neither does a problem.

Actions and idle items share one order: the built-in ranking does not prefer one kind of action over another, and an item asking for a merge is in the queue in its rank like any other. Each action's `since` lets a client, or a future strategy, rank by how long an action has waited.

## Read and unread

An agent response you have not read is **unread**. Unread titles are bold in `wi list` and the picker, like unread mail. Read state is tracked per item:

- On an item that is not waiting, unread only changes the display. Reading never moves the item in the queue. An unread response does not keep a working agent out of IN PROGRESS: when you or another client sends it a new message before you read its answer, it shows as working until it answers again.
- On a waiting item, an unread response puts the item back in NEEDS ATTENTION once its agent stops working, as every [action](#actions) does. Reading it returns the item to WAITING. This covers follow-up prompts sent to an item that waits for a review: the answer surfaces without clearing what it waits for.

The picker shows waiting alongside the agent's status, including busy items and waiting items with unread responses. The item name and blocker label share the available column width, borrowing space from each other when one is short. Only when both cannot fit does the picker truncate them, keeping a visible condition label. Conditions appear in yellow after `·`, without a redundant `waiting:` prefix. The complete condition remains searchable.

`wi switch`, the picker, and `wi next` mark the item read; other clients record the same fact with `wi attention read`. So does `wi wait`, because parking an item is a decision made after seeing it. If you opened something without really reading it, mark it unread again:

```bash
wi attention unread auth
wi attention read auth
```

A tmux client left attached to a pane never marks anything read while it stays; wi cannot tell whether you are looking at it. Switching away from an item's session with `wi switch`, the picker, or `wi next` marks the item you leave read, unless you marked it unread: a reply that finished while you watched is not news. A turn still running ends after that mark, so its reply is still unread.

Aborting a turn, with the web client's stop button, `wi agent control abort`, or the agent's own interrupt key, ends it normally: the agent is idle, not a problem, and the item comes back to NEEDS ATTENTION with an unread reply. The conversation marks the stopped reply as aborted, and the next message continues as usual.

An intermediate assistant or tool error does not end an active agent loop. Pi's hooks keep the item busy through retries, recovery, compaction, and queued work. `agent_settled` records completion: successful settlement is idle, and failed settlement is a problem. Pi also reports native current state from its selected branch. Moving with `/tree` to an earlier successful or empty branch can therefore clear an abandoned failure without another prompt; this is a state observation, not a new completion. Startup, compaction, and reload use the same reconciliation. Current-owner hooks take priority over intermediate native messages while the verified agent is online. Offline or failed agents remain problems. There is no error-recovery timeout, and live active loops are exempt from native-history staleness checks. These observations do not change the item's lifecycle.

Older agents without live hooks still use native-history inference. Installing Wi does not inject hooks into a running Pi process; explicitly restart that item’s agent to load the updated driver.

## Inspect the queue

```bash
wi attention queue
wi attention activity auth
wi list
```

The activity view shows the item's `observation.activity`: the daemon's compact record of prompt, completion, defer, read, and unread times. It does not scan event history or inspect a native conversation. Marker writes update that record in the same transaction as their history event.

The daemon's `attention.priority` setting selects the built-in ranking strategy; see [Configuration](../../reference/configuration/#attention-ranking).

## Move through ready work

```bash
wi next
```

`next` selects from the ranked attention queue and enters the selected item's TUI. It wraps when it reaches the end. It ranks the daemon's current observations, so it answers at once: agents report their own activity, and the daemon checks terminals and processes every 2 seconds and worktrees every 10. `wi next --inspect` waits for a live inspection of every active item first, which takes longer the more items are active.

Common variants combine an explicit action on the current item with selection of the next one:

```bash
wi next --defer                      # move the current ready item behind the others
wi next --wait --for "PR review"     # park the current item until a review lands
wi next --close                      # close safely as completed, then enter a distinct successor
```

These actions preserve successful partial outcomes. For example, a recorded defer remains even if entering the next tmux session fails.

## Use the queue from scripts

```bash
wi --json list | jq -r '.items[] | select(.attention_group == "ATTENTION_GROUP_NEEDS_ATTENTION") | .id'
wi --json next
```

`wi --json list` prints the `ListItems` response in attention order: each entry of `items` carries its `attention_group` and its `observation`, including `needs_attention`, `actions` and `activity`. `wi --json next` selects from the same order and prints the selected item's agent, but never attaches a terminal. Scripts that want another order can request the items and sort them themselves.

## Filter the working set

Attention uses the same label rules as `wi list`:

```bash
wi next --label +backend --label -blocked
```

Rules can come from configuration, `WI_LIST_LABELS`, and repeatable command-line flags. The command combines them and sends the result to the daemon as explicit label rules; the daemon applies no filter of its own.
