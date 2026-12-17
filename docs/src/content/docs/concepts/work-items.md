---
title: Work items
description: One bounded task, and the single record of its issue, change, conversation and review.
---

A work item is the unit everything in Wi attaches to: one bounded development task, and the single record of its issue, its change, its agent conversation and its review.

| Part | Contents | Read it with |
| --- | --- | --- |
| Issue | Title, description, labels, [lifecycle](../lifecycle/) and what it waits on, notes, attachments | `wi show`, `wi notes` |
| Change | An implementation branch from a recorded starting commit, in a [workspace](../workspaces/) while active | `wi workspace status`, `wi review diff` |
| Conversation | One primary [agent](../agents/) conversation, resumed by every later start | `wi switch`, `wi agent monitor` |
| Review | Captured revisions, threads, verdicts, the merge request and merge records | `wi review` |
| History | Append-only events naming who did what, and why | `wi events` |

Each item also has an [owner](../access/): you, or the item whose agent delegated it. The owner is who the agent works for, who is told when it answers, and who merges its work.

Because these are one record, they move together. Starting the item gives the agent a checkout on the item's branch and the item's description. The agent's finished turns become revisions under the same item, and a review of them reaches the same conversation. The item's upstream says where the work merges, and the merge is recorded where the task was stated.

## One objective

Give an item one objective and a clear completion condition: fix a defect, add a bounded feature, answer a specific question. Avoid items such as "Maintain the API" that have no natural end. Review the result, merge it where appropriate, and close the item. File unrelated discoveries as new items rather than widening the original.

## What remains durable

The item keeps its ID, title, description, lifecycle, labels, repository reference, branch specification, agent profile, conversation, review records and history. Worktrees, agent processes and terminals can disappear without erasing any of it, and closing the item keeps it all. Durability protects against interruptions and preserves completed work; it does not mean keeping an item active indefinitely.

## Capture and execution

```bash
wi new --desc-file task.md --title "Investigate cache invalidation"
```

Supply `--title` or explicitly use `--untitled`. The latter creates an editable `Untitled task` title and derives a slug such as `item-933sga1r` from the last eight characters of the item ID. The flags are mutually exclusive. `--slug` overrides either default; generated slug collisions receive numeric suffixes. The CLI never infers a title or slug from a description or prompt; `wi web` asks the daemon to generate a title in the background (see [Starting conversations](../../guides/web-chat/#starting-conversations)).

`--untitled` is only a creation option, not a durable classification. Later title edits leave the active slug and branch unchanged. Restore follows the normal current-title allocation policy. Creation selects a [registered repository](../repositories/) from the current item or an explicit `--repo NAME`.

Ordinary creation records backlog work without allocating a checkout or agent. Add `--start` to activate the item and send the configured startup message. `--prompt` implies `--start` and supplies only that message, not the description. Existing-item `start` and `resume` send no prompt. See [Delegate work](../../guides/delegation/).

## Descriptions are handoffs

Include the problem, relevant evidence, constraints, and an observable definition of done. The recipient should not need the conversation that produced the task.

```bash
wi show cache-race
```

`show` returns metadata and the description.

## Notes and attachments

The description stays the item's intent. Progress goes in its notes: short, timestamped, append-only lines for decisions, abandoned approaches, blockers, and milestones, which give a quick view of what was done and tried without reading the conversation. Operators and agents add them with `wi note`; they never raise attention.

Files that belong with the task but not in the repository, such as a report, a screenshot, or other evidence, can be attached with `wi attach`. A research task can ask for its findings as an attached `REPORT.md`. Attachments are kept with the item, outside Git, and each one adds a note.

## IDs and slugs

The ID is permanent; the active slug is a human-readable selector. Selectors can also use a unique ID prefix or an unambiguous active-item keyword. The command resolves what you type, or the item whose checkout contains the current directory, to an exact ID with the daemon (`ItemService.ResolveItem`) before acting; an ambiguous selector fails listing the candidates.

The slug is fixed at creation while the item remains active, including before its first checkout. Archiving clears it. Restoring to backlog allocates a fresh slug while retaining the ID and history.

The implementation branch specification is fixed at creation and survives close/reopen; a new active slug does not rename the branch. Title and description remain editable in every lifecycle state. Use `wi edit --title "New title"` for the current item or `wi edit --item SELECTOR --title "New title"` for another. `wi edit` with no edit flags opens title and description in an editor; the editor runs on the client, which then sends the result. Select closed items by ID. Updating them does not change the slug or branch, alter native conversation history, or automatically send a prompt. Auxiliary title suggestions update presentation only.

## Labels and deep work

```bash
wi edit --item cache-race --label backend --label reliability
wi list --label +backend --label -blocked
wi edit --item cache-race --deep
wi edit --item cache-race --no-deep
```

Labels organize tasks. Deep work is a separate classification subject to active-capacity limits; a label named `deep-work` does not enable it.
